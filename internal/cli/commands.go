package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/daemon"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/spawn"
)

type projectInfo struct {
	ID, Name, Path, Kind, SetupScript string
	Workspaces                        int
}

type agentState struct {
	Status, Event, SessionID, Message string
}

type terminalInfo struct {
	ID, WorkspaceID, Title, Dir, Agent string
	Command                            []string
	AgentState                         *agentState
	Running                            bool
	Lost                               bool // 上一个常驻进程留下、还没恢复，第一次操作它时恢复
	ExitCode                           *int
	Pid, Cols, Rows                    int
	IdleMs                             int64
}

type workspaceInfo struct {
	ID, ProjectID, Name, Path, Kind, Branch, BaseRef, Project, Label string
	Repos                                                            []struct{ Path, Base string }
	Terminals                                                        []terminalInfo
	Setup                                                            *struct {
		OK     bool
		Output string
	}
	Dirty *bool
}

// do 调用 RPC：--json 时原样输出结果，否则解到 v 再交给 human 打印。
func (e *env) do(method string, params, v any, human func()) error {
	var raw json.RawMessage
	if err := e.call(method, params, &raw); err != nil {
		return err
	}
	if v != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, v); err != nil {
			return err
		}
	}
	return e.emit(raw, human)
}

// doWait 是长等待版的 do：常驻进程交接给新进程（或重启）打断等待时，换到新进程上接着等，
// callWait 执行可重发长等待 RPC 并解码到 v，不直接输出（供复合命令内部串联使用）。
func (e *env) callWait(method string, params map[string]any, v any) error {
	start := time.Now()
	total, _ := params["timeoutMs"].(int64)
	var raw json.RawMessage
	for attempt := 1; ; attempt++ {
		err := e.call(method, params, &raw)
		if err == nil {
			break
		}
		if !rpc.Retryable(err) || attempt >= 10 {
			return err
		}
		var re *rpc.Error
		if errors.As(err, &re) && len(re.Data) > 0 {
			var data struct{ Resume string }
			if json.Unmarshal(re.Data, &data) == nil && data.Resume != "" {
				params["resume"] = data.Resume
			}
		}
		if method == "task.ask" && params["resume"] == "" {
			return err
		}
		if total > 0 {
			left := total - time.Since(start).Milliseconds()
			if left <= 0 {
				return err
			}
			params["timeoutMs"] = left
		}
		time.Sleep(300 * time.Millisecond)
	}
	if v != nil && len(raw) > 0 {
		return json.Unmarshal(raw, v)
	}
	return nil
}

// 超时按剩下的时间算。task.ask 打断时带回问题 ID，改成 resume，不再问一遍。
func (e *env) doWait(method string, params map[string]any, v any, human func()) error {
	var raw json.RawMessage
	if err := e.callWait(method, params, &raw); err != nil {
		return err
	}
	if v != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, v); err != nil {
			return err
		}
	}
	return e.emit(raw, human)
}

func (e *env) table() *tabwriter.Writer { return tabwriter.NewWriter(e.out, 0, 0, 2, ' ', 0) }

func termArg(pos []string) string {
	if len(pos) > 0 {
		return pos[0]
	}
	return os.Getenv("POSSE_TERMINAL_ID")
}

// --- daemon

func cmdDaemonStart(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("daemon start", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse daemon start")
	}
	if err := e.ensureDaemon(); err != nil {
		return err
	}
	return e.emit(map[string]bool{"running": true}, func() { fmt.Fprintln(e.out, "daemon running") })
}

func cmdDaemonRun(e *env, args []string) error {
	fs := flag.NewFlagSet("daemon run", flag.ContinueOnError)
	scrollback := fs.Int("scrollback-mb", 4, "scrollback kept per terminal, in MB")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		sig := <-sigs
		log.Printf("received %v, shutting down", sig)
		cancel()
	}()
	err := daemon.Run(ctx, daemon.Config{
		Home:            e.home,
		Scrollback:      *scrollback << 20,
		ShutdownTimeout: daemon.DefaultShutdownTimeout,
	})
	log.Printf("daemon exited: %v", err)
	return err
}

func cmdDaemonStatus(e *env, args []string) error {
	if e.host == "" && !e.daemonUp() {
		return e.emit(map[string]bool{"running": false}, func() { fmt.Fprintln(e.out, "daemon not running") })
	}
	var st struct {
		Version, Home      string
		Pid                int
		StartedAt          time.Time
		Terminals, Running int
		PTY                *struct {
			Active int `json:"active"`
			Limit  int `json:"limit"`
		} `json:"pty"`
		Sandbox *struct {
			Backend   string `json:"backend"`
			Available bool   `json:"available"`
			Error     string `json:"error,omitempty"`
		} `json:"sandbox,omitempty"`
		RSSKB, FootprintKB int64
	}
	return e.do("daemon.status", nil, &st, func() {
		fmt.Fprintf(e.out, "posse daemon %s, pid %d, up %s\nhome %s\nterminals %d (%d running), memory %.1f MB (rss %.1f MB)\n",
			st.Version, st.Pid, time.Since(st.StartedAt).Round(time.Second), st.Home, st.Terminals, st.Running,
			float64(st.FootprintKB)/1024, float64(st.RSSKB)/1024)
		if st.PTY != nil {
			if st.PTY.Limit > 0 {
				fmt.Fprintf(e.out, "pty %d / %d (managed active / system limit)\n", st.PTY.Active, st.PTY.Limit)
			} else {
				fmt.Fprintf(e.out, "pty %d active\n", st.PTY.Active)
			}
		}
		if st.Sandbox != nil {
			if st.Sandbox.Available {
				fmt.Fprintf(e.out, "sandbox %s (ok)\n", st.Sandbox.Backend)
			} else {
				fmt.Fprintf(e.out, "sandbox %s UNAVAILABLE: %s\n", st.Sandbox.Backend, st.Sandbox.Error)
			}
		}
	})
}

// callRunning 直接向当前已监听的 socket 发请求（不触发 ensureDaemon 自动拉起），供 stop / handoff 使用。
func (e *env) callRunning(timeout time.Duration, method string, params, out any) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return rpc.Call(ctx, e.socket, method, params, out)
}

func readDaemonPidFile(home string) int {
	if home == "" {
		return 0
	}
	b, err := os.ReadFile(filepath.Join(home, "possed.pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// probeRunningDaemon 优先通过零数据库依赖的 daemon.info 获取目标常驻进程的 Pid 与 Home；
// 兼容无 pid 字段或不支持 daemon.info 的旧版进程，以及数据库阻塞导致 daemon.status 超时的自救场景。
func (e *env) probeRunningDaemon() (pid int, home string, err error) {
	var info rpc.RemoteInfo
	infoErr := e.callRunning(3*time.Second, "daemon.info", nil, &info)
	if infoErr == nil {
		home = cmp.Or(info.Home, e.home)
		pid = info.Pid
		if pid <= 0 {
			pid = readDaemonPidFile(home)
		}
		return pid, home, nil
	}
	var re *rpc.Error
	if errors.As(infoErr, &re) && re.Code == rpc.CodeUnknown {
		var st struct {
			Pid  int
			Home string
		}
		if stErr := e.callRunning(3*time.Second, "daemon.status", nil, &st); stErr == nil {
			home = cmp.Or(st.Home, e.home)
			pid = st.Pid
			if pid <= 0 {
				pid = readDaemonPidFile(home)
			}
			return pid, home, nil
		}
	}
	if pid = readDaemonPidFile(e.home); pid > 0 {
		return pid, e.home, nil
	}
	return 0, e.home, infoErr
}

func cmdDaemonStop(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("daemon stop", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse daemon stop")
	}
	if !e.daemonUp() {
		return e.emit(map[string]bool{"running": false}, func() { fmt.Fprintln(e.out, "daemon not running") })
	}
	pid, home, err := e.probeRunningDaemon()
	if err != nil && !e.daemonUp() {
		return e.emit(map[string]bool{"running": false}, func() { fmt.Fprintln(e.out, "daemon not running") })
	}
	if err != nil {
		return err
	}
	if home != "" {
		if err := daemon.CheckDailyHomeGuard("daemon stop", home); err != nil {
			return err
		}
	}
	if err := e.callRunning(5*time.Second, "daemon.stop", nil, nil); err != nil && e.daemonUp() {
		return err
	}
	// 等进程真正退出：它在关闭终端期间 socket 已经消失
	if pid > 0 {
		for i := 0; i < 150 && syscall.Kill(pid, 0) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if syscall.Kill(pid, 0) == nil {
			return fmt.Errorf("daemon (pid %d) did not exit within 15s", pid)
		}
	} else {
		for i := 0; i < 150 && e.daemonUp(); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if e.daemonUp() {
			return errors.New("daemon did not exit within 15s")
		}
	}
	return e.emit(map[string]bool{"stopped": true}, func() { fmt.Fprintln(e.out, "daemon stopped") })
}

// cmdDaemonHandoff 让正在运行的常驻进程把终端交给用这个 posse 启动的新进程。
func cmdDaemonHandoff(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("daemon handoff", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse daemon handoff")
	}
	if !e.daemonUp() {
		return e.emit(map[string]bool{"running": false}, func() { fmt.Fprintln(e.out, "daemon not running") })
	}
	_, home, err := e.probeRunningDaemon()
	if err != nil {
		return err
	}
	if home != "" {
		if err := daemon.CheckDailyHomeGuard("daemon handoff", home); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	// 先准备好副本再交过去：旧版本的常驻进程不会自己做副本。准备不了就用原包，交接照常
	if rt, err := spawn.Runtime(exe, e.home); err == nil {
		exe = rt
	}
	var r struct{ Pid, Terminals int }
	params := map[string]any{"exe": exe}
	if os.Getenv("POSSE_ALLOW_DAILY") == "1" {
		params["allowDaily"] = true
	}
	return e.do("daemon.handoff", params, &r, func() {
		fmt.Fprintf(e.out, "handed %d terminals to the new daemon (pid %d)\n", r.Terminals, r.Pid)
	})
}

// cmdDaemonPruneRuntimes 在确认当前 home 常驻进程已完全停止（持 possed.lock）后，
// 经包级锁注销当前 home 的副本引用并回收无引用且无运行进程的副本。
func cmdDaemonPruneRuntimes(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("daemon prune-runtimes", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: posse daemon prune-runtimes")
	}
	if e.daemonUp() {
		return fmt.Errorf("daemon is still running for %s; stop it before pruning runtimes", e.home)
	}
	// 如果 home 存在，必须能拿到 possed.lock 才确认没有正在退出或运行中的 daemon；
	// Stat 返回非 NotExist 的错误时绝不跳过锁检查。
	if _, err := os.Stat(e.home); err == nil {
		lockPath := filepath.Join(e.home, "possed.lock")
		lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return fmt.Errorf("open daemon lock: %w", err)
		}
		defer lf.Close()
		if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("daemon lock is still held for %s; stop it before pruning runtimes", e.home)
		}
		defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat home %s: %w", e.home, err)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	id := spawn.BundleID(exe)
	if id == "" {
		return e.emit(map[string]any{"removed": []string{}}, func() { fmt.Fprintln(e.out, "removed 0 runtime copies") })
	}
	removed, err := spawn.PruneHome(id, e.home)
	if err != nil {
		return err
	}
	return e.emit(map[string]any{"removed": removed}, func() {
		fmt.Fprintf(e.out, "removed %d runtime copies\n", len(removed))
	})
}

func cmdDaemonMemory(e *env, args []string) error {
	fs := flag.NewFlagSet("daemon memory", flag.ContinueOnError)
	var expanded multiFlag
	fs.Var(&expanded, "expand", "terminal ID to expand per-process breakdown (repeatable)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse daemon memory [--expand T]...")
	}
	var out rpc.DaemonMemoryResult
	params := map[string]any{}
	if len(expanded) > 0 {
		params["expanded"] = []string(expanded)
	}
	return e.do("daemon.memory", params, &out, func() {
		fmt.Fprintf(e.out, "total: %.1f MiB\n", float64(out.TotalKB)/1024)
		for _, ws := range out.Workspaces {
			fmt.Fprintf(e.out, "  workspace %s (%s): %.1f MiB\n", ws.Label, ws.ID, float64(ws.KB)/1024)
			for _, tm := range ws.Terminals {
				fmt.Fprintf(e.out, "    %s  %.1f MiB  %s\n", tm.ID, float64(tm.KB)/1024, tm.Title)
			}
		}
		for _, pl := range out.Plugins {
			fmt.Fprintf(e.out, "  plugin %s (pid %d): %.1f MiB\n", pl.ID, pl.PID, float64(pl.KB)/1024)
		}
		if out.Truncated {
			fmt.Fprintln(e.out, "  (output truncated)")
		}
	})
}

func cmdDaemonAwake(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("daemon awake", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "daemon awake"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse daemon awake <off|auto|display>")
	}
	var out map[string]any
	return e.do("awake.set", map[string]any{"mode": pos[0]}, &out, func() {
		fmt.Fprintf(e.out, "keep-awake mode set to %s\n", pos[0])
	})
}

// --- projects

func cmdProjectAdd(e *env, args []string) error {
	fs := flag.NewFlagSet("project add", flag.ContinueOnError)
	name := fs.String("name", "", "")
	setup := fs.String("setup", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "project add"); err != nil {
		return err
	}
	var p projectInfo
	return e.do("project.add", map[string]any{"path": filePath(pos[0]), "name": *name, "setupScript": *setup}, &p, func() {
		fmt.Fprintf(e.out, "added %s project %s (%s) at %s\n", p.Kind, p.Name, p.ID, p.Path)
	})
}

func cmdProjectList(e *env, args []string) error {
	var ps []projectInfo
	return e.do("project.list", nil, &ps, func() {
		w := e.table()
		fmt.Fprintln(w, "NAME\tKIND\tWORKSPACES\tPATH\tID")
		for _, p := range ps {
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n", p.Name, p.Kind, p.Workspaces, p.Path, p.ID)
		}
		w.Flush()
	})
}

func cmdProjectSet(e *env, args []string) error {
	fs := flag.NewFlagSet("project set", flag.ContinueOnError)
	name := fs.String("name", "", "")
	setup := fs.String("setup", "", "")
	multi := fs.String("multi-repo", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "project set"); err != nil {
		return err
	}
	params := map[string]any{"project": absPath(pos[0])}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "name":
			params["name"] = *name
		case "setup":
			params["setupScript"] = *setup
		case "multi-repo":
			params["singleRepo"] = *multi == "off"
		}
	})
	if _, ok := params["singleRepo"]; ok && *multi != "on" && *multi != "off" {
		return fmt.Errorf("--multi-repo must be on or off")
	}
	var p projectInfo
	return e.do("project.set", params, &p, func() { fmt.Fprintf(e.out, "updated project %s\n", p.Name) })
}

type repoSetupInfo struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Path        string `json:"path"`
	Exists      bool   `json:"exists"`
	Trusted     bool   `json:"trusted"`
	Hash        string `json:"hash,omitempty"`
	TrustedHash string `json:"trustedHash,omitempty"`
	Content     string `json:"content,omitempty"`
	SetupScript string `json:"setupScript,omitempty"`
}

func cmdProjectTrustSetup(e *env, args []string) error {
	fs := flag.NewFlagSet("project trust-setup", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "")
	clear := fs.Bool("clear", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "project trust-setup"); err != nil {
		return err
	}
	if *yes && *clear {
		return fmt.Errorf("--yes and --clear are mutually exclusive")
	}
	proj := absPath(pos[0])
	if *clear {
		var out repoSetupInfo
		return e.do("project.trust_setup", map[string]any{"project": proj, "clear": true}, &out, func() {
			fmt.Fprintf(e.out, "cleared trusted setup hash for %s\n", out.ProjectName)
		})
	}
	var info repoSetupInfo
	if err := e.call("project.setup_info", map[string]any{"project": proj}, &info); err != nil {
		return err
	}
	if !info.Exists {
		return e.emit(info, func() {
			fmt.Fprintf(e.out, "%s not found in project %s\n", info.Path, info.ProjectName)
		})
	}
	if !*yes {
		return e.emit(info, func() {
			state := "untrusted"
			if info.Trusted {
				state = "trusted"
			}
			fmt.Fprintf(e.out, "project: %s\nscript:  %s (%s, sha256:%s)\n\n%s\n", info.ProjectName, info.Path, state, info.Hash, strings.TrimRight(info.Content, "\n"))
			if !info.Trusted {
				fmt.Fprintf(e.out, "\nreview the script above, then run: posse project trust-setup %s --yes\n", info.ProjectName)
			}
		})
	}
	var out repoSetupInfo
	return e.do("project.trust_setup", map[string]any{"project": proj, "hash": info.Hash}, &out, func() {
		fmt.Fprintf(e.out, "trusted %s for %s (sha256:%s)\n", out.Path, out.ProjectName, out.Hash)
	})
}

func cmdProjectRm(e *env, args []string) error {
	fs := flag.NewFlagSet("project rm", flag.ContinueOnError)
	force := fs.Bool("force", false, "")
	discard := fs.Bool("discard-files", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "project rm"); err != nil {
		return err
	}
	var r struct{ Left []string }
	return e.do("project.rm", map[string]any{"project": absPath(pos[0]), "force": *force, "discardFiles": *discard}, &r, func() {
		fmt.Fprintf(e.out, "removed project %s (files kept)\n", pos[0])
		for _, l := range r.Left {
			fmt.Fprintf(e.out, "kept %s: the project directory is gone, so its uncommitted changes cannot be checked (pass --discard-files to delete it)\n", l)
		}
	})
}

func cmdProjectReorder(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("project reorder", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "project reorder"); err != nil {
		return err
	}
	var ps []projectInfo
	return e.do("project.reorder", map[string]any{"projects": pos}, &ps, func() {
		fmt.Fprintf(e.out, "reordered %d project(s)\n", len(ps))
	})
}

// --- workspaces

func cmdWorkspaceCreate(e *env, args []string) error {
	fs := flag.NewFlagSet("workspace create", flag.ContinueOnError)
	mode := fs.String("mode", "auto", "")
	branch := fs.String("branch", "", "")
	base := fs.String("base", "", "")
	repos := fs.String("repos", "", "")
	path := fs.String("path", "", "")
	noSetup := fs.Bool("no-setup", false, "")
	agentName := fs.String("agent", "", "")
	model := fs.String("model", "", "")
	effort := fs.String("effort", "", "")
	fast := fs.Bool("fast", false, "")
	noFast := fs.Bool("no-fast", false, "")
	prompt := fs.String("prompt", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	fastOpt, err := parseFastFlag(*fast, *noFast)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "workspace create"); err != nil {
		return err
	}
	if *path != "" {
		if abs, err := filepath.Abs(*path); err == nil {
			*path = abs
		}
	}
	var w workspaceInfo
	params := map[string]any{"project": absPath(pos[0]), "name": pos[1], "mode": *mode, "branch": *branch, "base": *base, "path": *path,
		"noSetup": *noSetup, "agent": *agentName, "model": *model, "effort": *effort, "prompt": *prompt, "repos": splitList(*repos)}
	if fastOpt != nil {
		params["fast"] = *fastOpt
	}
	return e.do("workspace.create", params, &w, func() {
		fmt.Fprintf(e.out, "created %s workspace %s (%s) at %s\n", w.Kind, w.Label, w.ID, w.Path)
		switch {
		case len(w.Repos) > 0:
			fmt.Fprintf(e.out, "branch %s in", w.Branch)
			for _, r := range w.Repos {
				fmt.Fprintf(e.out, " %s (from %s)", r.Path, r.Base)
			}
			fmt.Fprintln(e.out)
		case w.Branch != "" && w.BaseRef != "":
			fmt.Fprintf(e.out, "branch %s from %s\n", w.Branch, w.BaseRef)
		case w.Branch != "":
			fmt.Fprintf(e.out, "branch %s\n", w.Branch)
		}
		if w.Setup != nil {
			state := "ok"
			if !w.Setup.OK {
				state = "FAILED"
			}
			fmt.Fprintf(e.out, "setup %s\n%s\n", state, strings.TrimSpace(w.Setup.Output))
		}
		for _, t := range w.Terminals {
			fmt.Fprintf(e.out, "started %s in terminal %s\n", t.Agent, t.ID)
		}
	})
}

func printWorkspaces(w io.Writer, ws []workspaceInfo) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKSPACE\tKIND\tBRANCH\tTERMINALS\tPATH\tID")
	for _, x := range ws {
		branch := x.Branch
		if x.Dirty != nil && *x.Dirty {
			branch += "*"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", x.Label, x.Kind, dash(branch), terminalSummary(x.Terminals), x.Path, x.ID)
	}
	tw.Flush()
}

func terminalSummary(ts []terminalInfo) string {
	if len(ts) == 0 {
		return "-"
	}
	var parts []string
	for _, t := range ts {
		parts = append(parts, t.ID+":"+terminalState(t))
	}
	return strings.Join(parts, " ")
}

func terminalState(t terminalInfo) string {
	if t.Lost {
		return "lost"
	}
	if !t.Running {
		if t.ExitCode != nil {
			return fmt.Sprintf("exited(%d)", *t.ExitCode)
		}
		return "exited"
	}
	if t.AgentState != nil && t.AgentState.Status != "" {
		return t.Agent + "/" + t.AgentState.Status
	}
	if t.Agent != "" {
		return t.Agent
	}
	return "running"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func cmdWorkspaceList(e *env, args []string) error {
	fs := flag.NewFlagSet("workspace list", flag.ContinueOnError)
	project := fs.String("project", "", "")
	dirty := fs.Bool("dirty", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var ws []workspaceInfo
	return e.do("workspace.list", map[string]any{"project": absPath(*project), "dirty": *dirty}, &ws, func() { printWorkspaces(e.out, ws) })
}

func cmdWorkspaceShow(e *env, args []string) error {
	fs := flag.NewFlagSet("workspace show", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "workspace show"); err != nil {
		return err
	}
	var w workspaceInfo
	return e.do("workspace.show", map[string]any{"workspace": pos[0]}, &w, func() { printWorkspaces(e.out, []workspaceInfo{w}) })
}

func cmdWorkspaceRelocate(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("workspace relocate", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return need(nil, 2, "workspace relocate")
	}
	var w workspaceInfo
	return e.do("workspace.relocate", map[string]any{"workspace": pos[0], "path": filePath(pos[1])}, &w, func() {
		fmt.Fprintf(e.out, "relocated workspace %s to %s\n", w.Label, w.Path)
	})
}

func cmdWorkspaceCurrent(e *env, args []string) error {
	cwd, _ := os.Getwd()
	var w workspaceInfo
	return e.do("workspace.current", map[string]any{"terminalId": os.Getenv("POSSE_TERMINAL_ID"), "cwd": cwd}, &w, func() {
		printWorkspaces(e.out, []workspaceInfo{w})
	})
}

func cmdWorkspaceRm(e *env, args []string) error {
	fs := flag.NewFlagSet("workspace rm", flag.ContinueOnError)
	force := fs.Bool("force", false, "")
	delBranch := fs.Bool("delete-branch", false, "")
	discard := fs.Bool("discard-files", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "workspace rm"); err != nil {
		return err
	}
	var r struct {
		Left     string
		RepoGone bool
	}
	return e.do("workspace.rm", map[string]any{"workspace": pos[0], "force": *force, "deleteBranch": *delBranch, "discardFiles": *discard}, &r, func() {
		fmt.Fprintf(e.out, "removed workspace %s\n", pos[0])
		if r.Left != "" && r.RepoGone {
			fmt.Fprintf(e.out, "kept %s: the project directory is gone, so its uncommitted changes cannot be checked (pass --discard-files to delete it)\n", r.Left)
		} else if r.Left != "" {
			fmt.Fprintf(e.out, "kept %s: it still has other files (pass --force to delete them)\n", r.Left)
		}
	})
}

// --- terminals

func parseFastFlag(fast, noFast bool) (*bool, error) {
	if fast && noFast {
		return nil, fmt.Errorf("--fast and --no-fast are exclusive")
	}
	if fast {
		v := true
		return &v, nil
	}
	if noFast {
		v := false
		return &v, nil
	}
	return nil, nil
}

func cmdTerminalCreate(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal create", flag.ContinueOnError)
	agentName := fs.String("agent", "", "")
	model := fs.String("model", "", "")
	effort := fs.String("effort", "", "")
	fast := fs.Bool("fast", false, "")
	noFast := fs.Bool("no-fast", false, "")
	prompt := fs.String("prompt", "", "")
	cols := fs.Int("cols", 0, "")
	rows := fs.Int("rows", 0, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	fastOpt, err := parseFastFlag(*fast, *noFast)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal create"); err != nil {
		return err
	}
	var t terminalInfo
	params := map[string]any{"workspace": pos[0], "command": pos[1:], "agent": *agentName, "model": *model, "effort": *effort, "prompt": *prompt, "cols": *cols, "rows": *rows}
	if fastOpt != nil {
		params["fast"] = *fastOpt
	}
	return e.do("terminal.create", params, &t, func() {
		fmt.Fprintf(e.out, "%s\n", t.ID)
	})
}

func cmdTerminalList(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal list", flag.ContinueOnError)
	ws := fs.String("workspace", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var ts []terminalInfo
	return e.do("terminal.list", map[string]any{"workspace": *ws}, &ts, func() {
		w := e.table()
		fmt.Fprintln(w, "ID\tSTATE\tIDLE\tSIZE\tTITLE\tDIR")
		for _, t := range ts {
			fmt.Fprintf(w, "%s\t%s\t%s\t%dx%d\t%s\t%s\n", t.ID, terminalState(t),
				(time.Duration(t.IdleMs) * time.Millisecond).Round(time.Second), t.Cols, t.Rows, dash(t.Title), t.Dir)
		}
		w.Flush()
	})
}

func cmdTerminalShow(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal show", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	var t struct {
		terminalInfo
		Workspace     string
		Screen        []string
		CanUndoTurn   bool
		CanRedoTurn   bool
		LastTurnFiles int
		RedoTurnFiles int
		UndoTurnSeq   uint64
		RedoTurnSeq   uint64
	}
	return e.do("terminal.show", map[string]any{"terminal": termArg(pos)}, &t, func() {
		fmt.Fprintf(e.out, "%s  %s  %s  %dx%d  pid %d\n", t.ID, t.Workspace, terminalState(t.terminalInfo), t.Cols, t.Rows, t.Pid)
		if t.Title != "" {
			fmt.Fprintf(e.out, "title: %s\n", t.Title)
		}
		if t.AgentState != nil && t.AgentState.Message != "" {
			fmt.Fprintf(e.out, "agent: %s\n", t.AgentState.Message)
		}
		if t.CanUndoTurn || t.CanRedoTurn {
			var parts []string
			if t.CanUndoTurn {
				parts = append(parts, fmt.Sprintf("undo %d file(s) (seq %d)", t.LastTurnFiles, t.UndoTurnSeq))
			}
			if t.CanRedoTurn {
				parts = append(parts, fmt.Sprintf("redo %d file(s) (seq %d)", t.RedoTurnFiles, t.RedoTurnSeq))
			}
			fmt.Fprintf(e.out, "snapshots: %s\n", strings.Join(parts, ", "))
		}
		fmt.Fprintln(e.out, strings.Repeat("─", max(min(t.Cols, 120), 10)))
		fmt.Fprintln(e.out, strings.Join(trimTrailingEmpty(t.Screen), "\n"))
	})
}

func trimTrailingEmpty(lines []string) []string {
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func cmdTerminalRead(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal read", flag.ContinueOnError)
	lines := fs.Int("lines", 60, "")
	screen := fs.Bool("screen", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	var r struct{ Lines []string }
	return e.do("terminal.read", map[string]any{"terminal": termArg(pos), "lines": *lines, "screen": *screen}, &r, func() {
		out := r.Lines
		if *screen {
			out = trimTrailingEmpty(out)
		}
		fmt.Fprintln(e.out, strings.Join(out, "\n"))
	})
}

func cmdTerminalSend(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal send", flag.ContinueOnError)
	text := fs.String("text", "", "")
	enter := fs.Bool("enter", false, "")
	var keys multiFlag
	fs.Var(&keys, "key", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *text == "" && !*enter && len(keys) == 0 {
		return fmt.Errorf("usage: posse terminal send <terminal> [--text T] [--enter] [--key K]...")
	}
	return e.do("terminal.send", map[string]any{"terminal": termArg(pos), "text": *text, "enter": *enter, "keys": []string(keys)}, nil, func() {})
}

func cmdTerminalWait(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal wait", flag.ContinueOnError)
	forWhat := fs.String("for", "", "")
	idle := fs.Duration("idle", 3*time.Second, "")
	text := fs.String("text", "", "")
	status := fs.String("status", "", "")
	timeout := fs.Duration("timeout", 10*time.Minute, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	params := map[string]any{"terminal": termArg(pos), "for": *forWhat, "idleMs": idle.Milliseconds(), "text": *text,
		"status": *status, "timeoutMs": timeout.Milliseconds()}
	var r struct{ Terminal terminalInfo }
	return e.doWait("terminal.wait", params, &r, func() {
		fmt.Fprintf(e.out, "%s: %s\n", r.Terminal.ID, terminalState(r.Terminal))
	})
}

func cmdTerminalResize(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal resize", flag.ContinueOnError)
	cols := fs.Int("cols", 0, "")
	rows := fs.Int("rows", 0, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	var t terminalInfo
	return e.do("terminal.resize", map[string]any{"terminal": termArg(pos), "cols": *cols, "rows": *rows}, &t, func() {
		fmt.Fprintf(e.out, "%s: %dx%d\n", t.ID, t.Cols, t.Rows)
	})
}

func cmdTerminalClose(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal close", flag.ContinueOnError)
	grace := fs.Duration("grace", 2*time.Second, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal close"); err != nil {
		return err
	}
	return e.do("terminal.close", map[string]any{"terminal": pos[0], "graceMs": grace.Milliseconds()}, nil, func() {
		fmt.Fprintf(e.out, "closed %s\n", pos[0])
	})
}

// requireSelfFlag 在破坏性终端命令作用于调用方自身终端时要求显式传 --self，防止 agent 误杀自己。
func requireSelfFlag(target string, allowSelf bool, action string) error {
	if self := os.Getenv("POSSE_TERMINAL_ID"); self != "" && target == self && !allowSelf {
		return fmt.Errorf("refusing to %s your own terminal %s without --self", action, target)
	}
	return nil
}

func cmdTerminalRename(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal rename", flag.ContinueOnError)
	clearName := fs.Bool("clear", false, "reset custom terminal name to default")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal rename"); err != nil {
		return err
	}
	var name string
	if !*clearName {
		if len(pos) < 2 {
			return fmt.Errorf("usage: posse terminal rename <terminal> (<name> | --clear)")
		}
		name = strings.Join(pos[1:], " ")
	}
	var t terminalInfo
	return e.do("terminal.rename", map[string]any{"terminal": pos[0], "name": name}, &t, func() {
		if name == "" {
			fmt.Fprintf(e.out, "reset name of %s\n", pos[0])
			return
		}
		fmt.Fprintf(e.out, "renamed %s to %q\n", pos[0], name)
	})
}

func cmdTerminalPin(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("terminal pin", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal pin"); err != nil {
		return err
	}
	var out map[string]any
	return e.do("terminal.pin", map[string]any{"terminal": pos[0], "pinned": true}, &out, func() {
		fmt.Fprintf(e.out, "pinned %s\n", pos[0])
	})
}

func cmdTerminalUnpin(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal unpin", flag.ContinueOnError)
	ifNotParked := fs.Bool("if-not-parked", false, "refuse to remove if terminal is already parked")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal unpin"); err != nil {
		return err
	}
	var out map[string]any
	return e.do("terminal.pin", map[string]any{
		"terminal":    pos[0],
		"pinned":      false,
		"ifNotParked": *ifNotParked,
	}, &out, func() {
		fmt.Fprintf(e.out, "unpinned %s\n", pos[0])
	})
}

func cmdTerminalPark(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal park", flag.ContinueOnError)
	grace := fs.Duration("grace", 2*time.Second, "grace period before force killing")
	self := fs.Bool("self", false, "allow parking your own terminal")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal park"); err != nil {
		return err
	}
	if err := requireSelfFlag(pos[0], *self, "park"); err != nil {
		return err
	}
	var out map[string]any
	return e.do("terminal.park", map[string]any{"terminal": pos[0], "graceMs": grace.Milliseconds()}, &out, func() {
		fmt.Fprintf(e.out, "parked %s\n", pos[0])
	})
}

func cmdTerminalResume(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal resume", flag.ContinueOnError)
	cols := fs.Int("cols", 0, "")
	rows := fs.Int("rows", 0, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal resume"); err != nil {
		return err
	}
	var t terminalInfo
	return e.do("terminal.resume", map[string]any{"terminal": pos[0], "cols": *cols, "rows": *rows}, &t, func() {
		fmt.Fprintf(e.out, "resumed %s (%s)\n", t.ID, terminalState(t))
	})
}

func cmdTerminalRestart(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal restart", flag.ContinueOnError)
	grace := fs.Duration("grace", 2*time.Second, "grace period before force killing")
	cols := fs.Int("cols", 0, "")
	rows := fs.Int("rows", 0, "")
	self := fs.Bool("self", false, "allow restarting your own terminal")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal restart"); err != nil {
		return err
	}
	if err := requireSelfFlag(pos[0], *self, "restart"); err != nil {
		return err
	}
	var t terminalInfo
	return e.do("terminal.restart", map[string]any{
		"terminal": pos[0],
		"graceMs":  grace.Milliseconds(),
		"cols":     *cols,
		"rows":     *rows,
	}, &t, func() {
		fmt.Fprintf(e.out, "restarted %s (%s)\n", t.ID, terminalState(t))
	})
}

func cmdTerminalClear(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal clear", flag.ContinueOnError)
	redraw := fs.Bool("redraw", false, "trigger a redraw after clearing")
	self := fs.Bool("self", false, "allow clearing your own terminal")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal clear"); err != nil {
		return err
	}
	if err := requireSelfFlag(pos[0], *self, "clear"); err != nil {
		return err
	}
	var t terminalInfo
	return e.do("terminal.clear", map[string]any{"terminal": pos[0], "redraw": *redraw}, &t, func() {
		fmt.Fprintf(e.out, "cleared terminal buffer for %s\n", pos[0])
	})
}

func cmdTerminalSeen(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("terminal seen", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal seen"); err != nil {
		return err
	}
	var out map[string]any
	return e.do("terminal.seen", map[string]any{"terminal": pos[0]}, &out, func() {
		fmt.Fprintf(e.out, "marked %s seen\n", pos[0])
	})
}

func cmdTerminalCheatsheet(e *env, args []string) error {
	fs := flag.NewFlagSet("terminal cheatsheet", flag.ContinueOnError)
	agentName := fs.String("agent", "", "agent name (auto-detected from terminal if omitted)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "terminal cheatsheet"); err != nil {
		return err
	}
	ag := strings.TrimSpace(*agentName)
	if ag == "" {
		var t terminalInfo
		if err := e.call("terminal.get", map[string]any{"terminal": pos[0]}, &t); err != nil {
			return err
		}
		ag = t.Agent
	}
	var info cheatsheet.TerminalInfo
	return e.do("terminal.cheatsheet", map[string]any{"terminal": pos[0], "agent": ag}, &info, func() {
		if info.Version != "" {
			fmt.Fprintf(e.out, "version: %s\n", info.Version)
		}
		if len(info.Skills) == 0 {
			fmt.Fprintln(e.out, "no skills available")
			return
		}
		for _, sk := range info.Skills {
			fmt.Fprintf(e.out, "%-24s  %s\n", sk.Name, sk.Description)
		}
	})
}

func cmdAgentModels(e *env, args []string) error {
	fs := flag.NewFlagSet("agent models", flag.ContinueOnError)
	refresh := fs.Bool("refresh", false, "bypass cache and refresh from the agent")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "agent models"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("usage: posse agent models <agent> [--refresh]")
	}
	var list agent.ModelList
	return e.do("agent.models", map[string]any{"agent": pos[0], "refresh": *refresh}, &list, func() {
		if list.Error != "" {
			fmt.Fprintf(e.out, "error: %s\n", list.Error)
		}
		if len(list.Models) == 0 {
			fmt.Fprintf(e.out, "no models reported for %s\n", list.Agent)
			return
		}
		for _, m := range list.Models {
			mark := " "
			if m.Default {
				mark = "*"
			}
			line := fmt.Sprintf("%s %-32s", mark, m.ID)
			if m.Label != "" && m.Label != m.ID {
				line += "  " + m.Label
			}
			if len(m.Efforts) > 0 {
				line += "  efforts=" + strings.Join(m.Efforts, ",")
			}
			if m.SupportsFast {
				line += "  fast"
			}
			fmt.Fprintln(e.out, line)
		}
	})
}

// maxHookPayload 是交给常驻进程的 hook 输入上限。
const maxHookPayload = 1 << 20

// maxHookInput 是超过 maxHookPayload 时最多读进内存去拆字段的输入。解析时峰值内存约是输入的 3.5 倍
// （实测 20 MB 约 100 MB），32 MB 封顶约 120 MB；更大的（多半是截断或不是对象的 JSON）不带 payload 照样发事件。
var maxHookInput = 32 << 20

// readHookInput 读完 agent 交来的 hook 输入。超过 limit 的（大多是工具的输出 tool_response）从最大的
// 顶层字段丢起，直到不超过 limit：整份丢掉的话 agent_id、session_id 也没了，子 agent 的事件会记到主 agent 上。
func readHookInput(r io.Reader, limit int) []byte {
	head, _ := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if len(head) <= limit {
		return head
	}
	var fields map[string]json.RawMessage
	rest := io.LimitReader(r, int64(maxHookInput-len(head)))
	err := json.NewDecoder(io.MultiReader(bytes.NewReader(head), rest)).Decode(&fields)
	// 剩下的读掉丢弃，不留在内存里：提前关掉 stdin 的话 agent 写入时遇到管道断开
	io.Copy(io.Discard, r)
	if err != nil {
		return nil
	}
	size := 2
	for k, v := range fields {
		size += len(k) + len(v) + 4 // 引号、冒号、逗号
	}
	keys := slices.Collect(maps.Keys(fields))
	slices.SortFunc(keys, func(a, b string) int { return len(fields[b]) - len(fields[a]) })
	for _, k := range keys {
		if size <= limit {
			break
		}
		size -= len(k) + len(fields[k]) + 4
		delete(fields, k)
	}
	out, _ := json.Marshal(fields)
	return out
}

// cmdHook 由 agent 的 hooks 调用：不能拖慢或打断 agent，所以从不拉起常驻进程，出错也返回 0。
func cmdHook(e *env, args []string) error {
	if len(args) < 2 {
		fmt.Fprintln(e.errOut, "posse hook: usage: posse hook <agent> <event>")
		if len(args) == 1 && (args[0] == "cursor" || args[0] == "antigravity" || args[0] == "grok") {
			fmt.Fprintln(e.out, "{}")
		}
		return nil
	}
	// Cursor CLI 并入 Grok 前启动的会话还挂着旧插件：回空对象让它照常继续，不再上报
	if args[0] == "cursor" {
		fmt.Fprintln(e.out, "{}")
		return nil
	}
	if !slices.Contains(agent.Known, args[0]) {
		return nil
	}
	id := os.Getenv("POSSE_TERMINAL_ID")
	payload := readHookInput(os.Stdin, maxHookPayload)
	// agy 和 grok 要从 stdout 读一个 JSON 回应，空对象表示不干预；
	// 其他 agent 不能有随意的输出，Claude 会把它注入模型上下文，只写它认的回应
	hookReply := "{}"
	if args[0] == "antigravity" || args[0] == "grok" {
		defer func() { fmt.Fprintln(e.out, hookReply) }()
	}
	if id == "" {
		return nil
	}
	socket := os.Getenv("POSSE_SOCKET")
	if socket == "" {
		socket = e.socket
	}
	params := map[string]any{
		"terminalId": id,
		"agent":      args[0],
		"event":      args[1],
		"parentPid":  os.Getppid(),
	}
	if gen, err := strconv.ParseInt(os.Getenv("POSSE_TERMINAL_GEN"), 10, 64); err == nil && gen > 0 {
		params["runGen"] = gen
	}
	if tok := os.Getenv("POSSE_RESUME_TOKEN"); tok != "" {
		params["resumeToken"] = tok
	}
	if json.Valid(payload) {
		params["payload"] = json.RawMessage(payload)
	}
	// Antigravity 的 PreToolUse 必须显式返回 decision 字段（空对象 {} 会被 agy 视作 deny）：
	// 1. 只读角色（POSSE_READONLY=1）：仅放行安全只读调用，其余立刻硬拒绝（不挂起审批、绝不放行）；
	// 2. 绑定角色的写路径白名单（WritePaths）：越界或无法校验策略时立刻硬拒绝；
	// 3. 飞书审批模式（POSSE_LARK_APPROVAL=1）：安全只读直接 allow，写操作/非只读/MCP 挂起等飞书审批，超时 deny；
	// 4. 普通终端：直接 allow。
	if args[0] == "antigravity" && args[1] == "PreToolUse" {
		if os.Getenv("POSSE_READONLY") == "1" {
			if isSafeReadOnlyToolCall(socket, payload) || isSafeManagedDispatchToolCall(payload) {
				hookReply = `{"decision":"allow"}`
			} else {
				hookReply = antigravityDenyDecision(readOnlyDenyReason("antigravity", payload))
			}
			return nil
		}
		if ok, reason := checkBotWritePaths(socket, "antigravity", payload); !ok {
			hookReply = antigravityDenyDecision(reason)
			return nil
		}
		if !externalApprovalEnabled() || isSafeReadOnlyToolCall(socket, payload) || isSafeManagedDispatchToolCall(payload) {
			hookReply = `{"decision":"allow"}`
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 190*time.Second)
		var out struct {
			Behavior string `json:"behavior"`
		}
		err := rpc.Call(ctx, socket, "hook.permission.hold", params, &out)
		for rpc.Retryable(err) && ctx.Err() == nil {
			time.Sleep(300 * time.Millisecond)
			err = rpc.Call(ctx, socket, "hook.permission.hold", params, &out)
		}
		cancel()
		if err != nil {
			fmt.Fprintln(e.errOut, "posse hook:", err)
		}
		hookReply = antigravityPermissionDecision(out.Behavior)
		return nil
	}
	// Grok PreToolUse（matcher=".*"，failClosed=true）：
	// 1. 先起 190s 总预算覆盖策略加载与审批挂起，确保早于 200s hook 超时收口；
	// 2. AskUserQuestion / AskQuestion：飞书无人值守通道下拒绝原生终端提问弹窗；本地主聊回落 hook.event 记录等待态；
	// 3. 受控会话（外部审批 / 只读 / 绑定机器人 / 受限沙箱）下若载荷为空、畸形或被截断（toolInputTruncated），按 fail-closed 拒绝；
	// 4. POSSE_READONLY=1 或机器人实时策略降级为 readonly 时硬拦截非只读工具；
	// 5. 绑定机器人或受限沙箱的文件写工具执行 WritePaths/沙箱校验，越界立刻硬拒绝；
	// 6. 普通终端（未开外部审批）直接返回空对象，零 RPC 放行；
	// 7. 外部审批模式：安全只读工具与受控派单直通 allow，其余挂起 hook.permission.hold，超时 fail-closed 拒绝。
	if args[0] == "grok" && args[1] == "PreToolUse" {
		deadline := time.Now().Add(190 * time.Second)
		gp := parseGrokToolPayload(payload)
		envSandbox := strings.ToLower(strings.TrimSpace(os.Getenv("POSSE_SANDBOX")))
		botID := strings.TrimSpace(os.Getenv("POSSE_BOT_ID"))
		guarded := externalApprovalEnabled() || os.Getenv("POSSE_READONLY") == "1" || botID != "" || (envSandbox != "" && envSandbox != agent.SandboxHost)
		if guarded && (len(payload) == 0 || !json.Valid(payload) || gp.tool == "" || gp.inputTruncated) {
			hookReply = antigravityDenyDecision("Blocked by Posse: incomplete or truncated tool payload")
			return nil
		}
		if gp.tool == "AskUserQuestion" || gp.tool == "AskQuestion" || gp.tool == "ask_user_question" {
			if os.Getenv("POSSE_LARK_APPROVAL") == "1" {
				hookReply = antigravityDenyDecision("Interactive terminal question is unavailable in Feishu chat; ask the user directly in your text reply.")
				return nil
			}
		} else {
			readonlyEnforced := os.Getenv("POSSE_READONLY") == "1"
			if !readonlyEnforced && botID != "" {
				if entry, ok := loadBotPolicyForHook(socket, botID); ok && entry.Permission == "readonly" {
					readonlyEnforced = true
				}
			}
			if readonlyEnforced {
				if isSafeGrokReadOnlyToolCall(socket, gp) || isSafeGrokManagedDispatchToolCall(gp) {
					hookReply = `{"decision":"allow"}`
				} else {
					hookReply = antigravityDenyDecision(readOnlyDenyReason("grok", payload))
				}
				return nil
			}
			if ok, reason := checkBotWritePaths(socket, "grok", payload); !ok {
				hookReply = antigravityDenyDecision(reason)
				return nil
			}
			if !externalApprovalEnabled() {
				return nil
			}
			if isSafeGrokReadOnlyToolCall(socket, gp) || isSafeGrokManagedDispatchToolCall(gp) {
				hookReply = `{"decision":"allow"}`
				return nil
			}
			rem := time.Until(deadline)
			if rem <= 0 {
				hookReply = antigravityPermissionDecision("")
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), rem)
			var out struct {
				Behavior string `json:"behavior"`
			}
			err := rpc.Call(ctx, socket, "hook.permission.hold", params, &out)
			for rpc.Retryable(err) && ctx.Err() == nil {
				time.Sleep(300 * time.Millisecond)
				err = rpc.Call(ctx, socket, "hook.permission.hold", params, &out)
			}
			cancel()
			if err != nil {
				fmt.Fprintln(e.errOut, "posse hook:", err)
			}
			hookReply = antigravityPermissionDecision(out.Behavior)
			return nil
		}
	}
	// Claude PreToolUse：
	// 1. 只读角色（POSSE_READONLY=1）：硬拦截全部工具（matcher="*"），防止用户全局 permissions.allow 绕过 PermissionRequest；
	// 2. 非只读但绑定了全局角色：校验文件写工具的 WritePaths 白名单，越界时硬拒绝；放行时绝不输出 allow，以免绕过 ask 审批。
	if args[0] == "claude" && args[1] == "PreToolUse" {
		if os.Getenv("POSSE_READONLY") == "1" {
			if isSafeClaudeReadOnlyRequest(socket, payload) || isSafeClaudeManagedDispatchRequest(payload) {
				fmt.Fprintln(e.out, claudePreToolDecision("allow", ""))
			} else {
				fmt.Fprintln(e.out, claudePreToolDecision("deny", readOnlyDenyReason("claude", payload)))
			}
			return nil
		}
		if ok, reason := checkBotWritePaths(socket, "claude", payload); !ok {
			fmt.Fprintln(e.out, claudePreToolDecision("deny", reason))
			return nil
		}
	}
	// Codex 只读角色双保险：除启动 -s read-only -a never 外，PermissionRequest 也直接硬拒绝。
	if args[0] == "codex" && args[1] == "PermissionRequest" && os.Getenv("POSSE_READONLY") == "1" {
		fmt.Fprintln(e.out, permissionDecision("deny"))
		return nil
	}
	// Claude 的 PermissionRequest 可以在 stdout 带回决定。其余事件仍是 2 秒，并且不输出。
	if args[0] == "claude" && args[1] == "PermissionRequest" {
		if os.Getenv("POSSE_READONLY") == "1" {
			if isSafeClaudeReadOnlyRequest(socket, payload) || isSafeClaudeManagedDispatchRequest(payload) {
				fmt.Fprintln(e.out, permissionDecision("allow"))
			} else {
				fmt.Fprintln(e.out, permissionDecision("deny"))
			}
			return nil
		}
		wait := 35 * time.Second
		extApproval := externalApprovalEnabled()
		if extApproval {
			if isSafeClaudeReadOnlyRequest(socket, payload) || isSafeClaudeManagedDispatchRequest(payload) {
				fmt.Fprintln(e.out, permissionDecision("allow"))
				return nil
			}
			wait = 190 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		var out struct {
			Behavior string `json:"behavior"`
		}
		err := rpc.Call(ctx, socket, "hook.permission.hold", params, &out)
		// 常驻进程交接时被打断：到新进程上再挂一次
		for rpc.Retryable(err) && ctx.Err() == nil {
			time.Sleep(300 * time.Millisecond)
			err = rpc.Call(ctx, socket, "hook.permission.hold", params, &out)
		}
		cancel()
		if err == nil {
			if line := permissionDecision(out.Behavior); line != "" {
				fmt.Fprintln(e.out, line)
			}
			return nil
		}
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeUnknown {
			fmt.Fprintln(e.errOut, "posse hook:", err)
			// 后台群聊 / 飞书外部审批若因超时或断连失败，按 fail-closed 返回 deny，防止隐藏 PTY 退回交互 TUI 挂死。
			if extApproval {
				fmt.Fprintln(e.out, permissionDecision("deny"))
			}
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out struct {
		SessionTitle string `json:"sessionTitle"`
		Deliver      string `json:"deliver"`
		Brief        string `json:"brief"`
	}
	if err := rpc.Call(ctx, socket, "hook.event", params, &out); err != nil {
		fmt.Fprintln(e.errOut, "posse hook:", err)
	}
	// 常驻进程交来的任务提醒：工具做完时进上下文，本轮结束时让 agent 接着处理
	if out.Deliver != "" {
		if args[0] == "antigravity" || args[0] == "grok" {
			hookReply = agent.DeliveryOutput(args[0], args[1], out.Deliver)
		} else {
			fmt.Fprintln(e.out, agent.DeliveryOutput(args[0], args[1], out.Deliver))
		}
		return nil
	}
	// posse session title 给 Claude 起的标题：它只从 UserPromptSubmit 的回应里接受改名
	if args[0] == "claude" && args[1] == "UserPromptSubmit" && out.SessionTitle != "" {
		b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": "UserPromptSubmit", "sessionTitle": out.SessionTitle,
		}})
		fmt.Fprintln(e.out, string(b))
	}
	// 新会话：这个目录最近几条会话，给模型接着用
	if out.Brief != "" {
		line := agent.DeliveryOutput(args[0], args[1], out.Brief)
		if args[0] == "antigravity" || args[0] == "grok" {
			if args[1] == "SessionStart" {
				hookReply = line
			}
		} else {
			fmt.Fprintln(e.out, line)
		}
	}
	return nil
}

// externalApprovalEnabled 报告当前 worker 是否运行在群聊或飞书外部审批模式。
func externalApprovalEnabled() bool {
	return os.Getenv("POSSE_LARK_APPROVAL") == "1" || os.Getenv("POSSE_EXTERNAL_APPROVAL") == "1"
}

// claudePreToolDecision 是交回给 Claude Code PreToolUse 的硬拦截决定。
func claudePreToolDecision(behavior, reason string) string {
	if behavior != "allow" && behavior != "deny" {
		return ""
	}
	out := map[string]any{
		"hookEventName":      "PreToolUse",
		"permissionDecision": behavior,
	}
	if reason != "" {
		out["permissionDecisionReason"] = reason
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": out})
	return string(b)
}

// permissionDecision 是交回给 Claude Code 的决定。空字符串表示不干预，让 TUI 自己弹框。
func permissionDecision(behavior string) string {
	if behavior != "allow" && behavior != "deny" {
		return ""
	}
	b, _ := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName": "PermissionRequest",
			"decision":      map[string]string{"behavior": behavior},
		},
	})
	return string(b)
}

// antigravityPermissionDecision 是交回给 agy PreToolUse 的决定。
// agy 要求 decision 必填；飞书 worker 侧带 --dangerously-skip-permissions，超时或未决定时必须返回 deny，绝不自动放行。
func antigravityPermissionDecision(behavior string) string {
	switch behavior {
	case "allow":
		return `{"decision":"allow"}`
	case "deny":
		return `{"decision":"deny","reason":"Denied in Posse/Feishu"}`
	default:
		return `{"decision":"deny","reason":"Permission approval timed out in Posse/Feishu"}`
	}
}

// currentLarkScratchRoots 解析当前飞书 hook 生效的只读策略：
// 生产 hook 一律失效关闭，不信任启动环境变量回退；仅当 POSSE_LARK_BOT_ID 与 POSSE_HOME 均非空时
// 实时读取最新 lark-bots.json（缺失标识、机器人不存在或配置已清空均置空切片，确保即时撤销无盲区）。
func currentLarkScratchRoots() agent.ScratchRoots {
	roots := agent.DefaultScratchRoots()
	roots.ReadOnlyHosts = nil
	roots.TrustedScripts = nil
	botID := strings.TrimSpace(os.Getenv("POSSE_LARK_BOT_ID"))
	posseHome := strings.TrimSpace(os.Getenv("POSSE_HOME"))
	if botID == "" || posseHome == "" {
		return roots
	}
	cfg, err := lark.LoadConfig(posseHome)
	if err != nil {
		return roots
	}
	for _, b := range cfg.Bots {
		if b.ID == botID {
			roots.ReadOnlyHosts = b.ReadOnlyHosts
			roots.TrustedScripts = b.TrustedScripts
			if b.IsUserMode() && b.Enabled {
				if chatID := validBoundLarkChatID(os.Getenv("POSSE_LARK_CHAT_ID")); chatID != "" {
					if _, ok := b.ChatOverrideOf(chatID); ok {
						roots.BoundLarkChatID = chatID
					}
				}
			}
			break
		}
	}
	return roots
}

func validBoundLarkChatID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || strings.HasPrefix(id, "task:") || strings.ContainsAny(id, " \t\r\n/\\") {
		return ""
	}
	return id
}

func currentBoundLarkChatID() string {
	chatID := validBoundLarkChatID(os.Getenv("POSSE_LARK_CHAT_ID"))
	botID := strings.TrimSpace(os.Getenv("POSSE_LARK_BOT_ID"))
	posseHome := strings.TrimSpace(os.Getenv("POSSE_HOME"))
	if chatID == "" || botID == "" || posseHome == "" {
		return ""
	}
	cfg, err := lark.LoadConfig(posseHome)
	if err != nil {
		return ""
	}
	for _, b := range cfg.Bots {
		if b.ID == botID && b.IsUserMode() && b.Enabled {
			if _, ok := b.ChatOverrideOf(chatID); ok {
				return chatID
			}
			return ""
		}
	}
	return ""
}

func antigravityDenyDecision(reason string) string {
	if strings.TrimSpace(reason) == "" {
		reason = "Blocked by Posse bot policy"
	}
	b, _ := json.Marshal(map[string]string{"decision": "deny", "reason": reason})
	return string(b)
}

// readOnlyDenyReason 为只读机器人被拦截的 shell 命令补充离线只读沙箱改写指引，减少无效试错。
func readOnlyDenyReason(agentName string, payload []byte) string {
	const base = "Blocked by Posse read-only bot"
	if len(payload) == 0 {
		return base
	}
	var cmdLine string
	switch agentName {
	case "antigravity":
		var p struct {
			ToolCall struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"toolCall"`
		}
		if json.Unmarshal(payload, &p) == nil && p.ToolCall.Name == "run_command" {
			cmdLine, _ = p.ToolCall.Args["CommandLine"].(string)
		}
	case "claude":
		var p struct {
			ToolName  string         `json:"tool_name"`
			ToolInput map[string]any `json:"tool_input"`
		}
		if json.Unmarshal(payload, &p) == nil && p.ToolName == "Bash" {
			cmdLine, _ = p.ToolInput["command"].(string)
		}
	case "grok":
		gp := parseGrokToolPayload(payload)
		if isGrokShellTool(gp.tool) {
			cmdLine = grokShellCommand(gp.input)
		}
	}
	cmdLine = strings.TrimSpace(cmdLine)
	if cmdLine == "" {
		return base
	}
	if len(cmdLine) <= 240 && !strings.ContainsAny(cmdLine, "\n\r") {
		return base + "; for offline read-only analysis retry with: posse sandbox exec -- /bin/sh -c " + agent.Quote(cmdLine)
	}
	return base + "; for offline read-only analysis use: posse sandbox exec -- <command>"
}

// loadBotPolicyForHook 读取指定机器人的安全策略：
// 优先读 $POSSE_HOME/bot-policies.json（零 RPC、毫秒级、热交接期间不受断连影响且实时生效）；
// 快照缺失、损坏或未命中时回退带退避重试的 bot.get RPC；均失败时返回 ok=false（fail-closed）。
func loadBotPolicyForHook(socket, botID string) (agent.BotPolicyEntry, bool) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return agent.BotPolicyEntry{}, false
	}
	if home := strings.TrimSpace(os.Getenv("POSSE_HOME")); home != "" {
		if entry, ok, err := agent.LoadBotPolicy(home, botID); err == nil && ok {
			return entry, true
		}
	}
	if socket == "" {
		return agent.BotPolicyEntry{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var bot struct {
		Permission        string   `json:"permission"`
		Sandbox           string   `json:"sandbox"`
		WritePaths        []string `json:"writePaths"`
		ReadOnlyHosts     []string `json:"readOnlyHosts"`
		TrustedScripts    []string `json:"trustedScripts"`
		AllowedMCPServers []string `json:"allowedMcpServers"`
		AllowedPlugins    []string `json:"allowedPlugins"`
	}
	err := rpc.Call(ctx, socket, "bot.get", map[string]string{"id": botID}, &bot)
	for rpc.Retryable(err) && ctx.Err() == nil {
		time.Sleep(150 * time.Millisecond)
		err = rpc.Call(ctx, socket, "bot.get", map[string]string{"id": botID}, &bot)
	}
	if err != nil {
		return agent.BotPolicyEntry{}, false
	}
	return agent.BotPolicyEntry{
		Permission:        bot.Permission,
		Sandbox:           bot.Sandbox,
		WritePaths:        bot.WritePaths,
		ReadOnlyHosts:     bot.ReadOnlyHosts,
		TrustedScripts:    bot.TrustedScripts,
		AllowedMCPServers: bot.AllowedMCPServers,
		AllowedPlugins:    bot.AllowedPlugins,
	}, true
}

// checkBotWritePaths 校验 Claude / Antigravity / Grok 非只读机器人的文件写工具是否落在沙箱边界与 WritePaths 白名单内。
// 无 POSSE_BOT_ID 且无收紧 POSSE_SANDBOX 时直接放行；策略不可读或任一目标越界时 fail-closed 拒绝。
func checkBotWritePaths(socket, agentName string, payload []byte) (bool, string) {
	botID := strings.TrimSpace(os.Getenv("POSSE_BOT_ID"))
	envSandbox := strings.ToLower(strings.TrimSpace(os.Getenv("POSSE_SANDBOX")))
	if botID == "" && (envSandbox == "" || envSandbox == agent.SandboxHost) {
		return true, ""
	}
	isWrite, targets, hookCwd := agent.ExtractWriteTargets(agentName, payload)
	if !isWrite {
		return true, ""
	}
	var entry agent.BotPolicyEntry
	if botID != "" {
		var ok bool
		entry, ok = loadBotPolicyForHook(socket, botID)
		if !ok {
			return false, "Blocked by Posse bot policy: unable to verify bot writePaths"
		}
		if entry.Permission == "readonly" {
			return false, "Blocked by Posse read-only bot"
		}
	}
	effSandbox := envSandbox
	if entry.Sandbox != "" {
		if effSandbox == "" {
			effSandbox = entry.Sandbox
		} else {
			effSandbox = agent.CapSandbox(effSandbox, entry.Sandbox)
		}
	}
	wsRoot := strings.TrimSpace(os.Getenv("POSSE_WORKSPACE_PATH"))
	roots := agent.DefaultScratchRoots()
	if len(targets) == 0 {
		// 写工具未能提取出具体目标路径时，若存在收紧沙箱或写路径白名单，按 fail-closed 拒绝。
		targets = []string{""}
	}
	for _, targetPath := range targets {
		switch effSandbox {
		case agent.SandboxReadOnly:
			if targetPath == "" || !agent.IsSafeDiscussionWritePath(targetPath, roots) {
				return false, "Blocked by Posse readonly sandbox: file writes outside controlled notes directory are denied"
			}
		case agent.SandboxWorkspace:
			matched, resolved := agent.MatchWorkspaceSandboxWrite(wsRoot, hookCwd, targetPath, roots)
			if !matched {
				shown := targetPath
				if shown == "" {
					shown = resolved
				}
				return false, fmt.Sprintf("Blocked by Posse workspace sandbox: %q is outside workspace or targets protected .git metadata", shown)
			}
		}
		if len(entry.WritePaths) > 0 {
			matched, resolved := agent.MatchWritePaths(wsRoot, hookCwd, targetPath, entry.WritePaths, roots)
			if !matched {
				shown := targetPath
				if shown == "" {
					shown = resolved
				}
				return false, fmt.Sprintf("Blocked by Posse bot writePaths: %q is outside allowed paths (%s)", shown, strings.Join(entry.WritePaths, ", "))
			}
		}
	}
	return true, ""
}

// currentReadOnlyScratchRoots 解析当前生效的只读白名单：
// 绑定了全局机器人（POSSE_BOT_ID）时优先读本地策略快照（bot-policies.json），未命中再回退 bot.get RPC；
// 未绑定机器人时回退读取 lark-bots.json。失败时 fail-closed 置空切片。
func currentReadOnlyScratchRoots(socket string) agent.ScratchRoots {
	botID := strings.TrimSpace(os.Getenv("POSSE_BOT_ID"))
	if botID != "" {
		roots := agent.DefaultScratchRoots()
		roots.ReadOnlyHosts = nil
		roots.TrustedScripts = nil
		roots.AllowedMCPServers = nil
		if entry, ok := loadBotPolicyForHook(socket, botID); ok {
			roots.ReadOnlyHosts = entry.ReadOnlyHosts
			roots.TrustedScripts = entry.TrustedScripts
			roots.AllowedMCPServers = entry.AllowedMCPServers
		}
		roots.BoundLarkChatID = currentBoundLarkChatID()
		return roots
	}
	return currentLarkScratchRoots()
}

// managedDispatchAllowedInHook 报告当前 hook 上下文是否允许快速放行受控托管派单命令形态：
// 只读角色（POSSE_READONLY=1）仅在顶层讨论主会话（携带 POSSE_DISCUSSION 且非定时任务）下放行，
// 托管子任务 worker、定时任务与独立只读终端均不放行；daemon 侧仍通过内核 peerPID 与讨论成员表做终极校验。
func managedDispatchAllowedInHook() bool {
	if strings.TrimSpace(os.Getenv("POSSE_SCHEDULE_ID")) != "" {
		return false
	}
	if os.Getenv("POSSE_READONLY") == "1" {
		return strings.TrimSpace(os.Getenv("POSSE_DISCUSSION")) != ""
	}
	return true
}

// isSafeManagedDispatchToolCall 在 ask 外部审批模式或顶层只读讨论主会话下放行受控托管派单命令形态，
// 实际权限与并发上限由 daemon 侧强校验。
func isSafeManagedDispatchToolCall(payload []byte) bool {
	if len(payload) == 0 || !managedDispatchAllowedInHook() {
		return false
	}
	var p struct {
		ToolCall struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"toolCall"`
	}
	if json.Unmarshal(payload, &p) != nil || p.ToolCall.Name != "run_command" {
		return false
	}
	cmdLine, _ := p.ToolCall.Args["CommandLine"].(string)
	return agent.IsSafeManagedDispatchCommandLine(cmdLine)
}

// isSafeClaudeManagedDispatchRequest 在 Claude ask 外部审批模式或顶层只读讨论主会话下放行受控托管派单命令形态，
// 实际权限与并发上限由 daemon 侧强校验。
func isSafeClaudeManagedDispatchRequest(payload []byte) bool {
	if len(payload) == 0 || !managedDispatchAllowedInHook() {
		return false
	}
	var p struct {
		ToolName  string         `json:"tool_name"`
		ToolInput map[string]any `json:"tool_input"`
	}
	if json.Unmarshal(payload, &p) != nil || p.ToolName != "Bash" {
		return false
	}
	cmdLine, _ := p.ToolInput["command"].(string)
	return agent.IsSafeManagedDispatchCommandLine(cmdLine)
}

type grokToolPayload struct {
	tool           string
	input          map[string]any
	cwd            string
	resolvedPath   string
	inputTruncated bool
}

func parseGrokToolPayload(payload []byte) grokToolPayload {
	if len(payload) == 0 {
		return grokToolPayload{}
	}
	var raw struct {
		ToolName            string         `json:"tool_name"`
		ToolNameCamel       string         `json:"toolName"`
		ToolInput           map[string]any `json:"tool_input"`
		ToolInputCamel      map[string]any `json:"toolInput"`
		Cwd                 string         `json:"cwd"`
		ResolvedPath        string         `json:"resolvedPath"`
		ResolvedPathSnake   string         `json:"resolved_path"`
		ToolInputTruncated  bool           `json:"toolInputTruncated"`
		ToolInputTruncSnake bool           `json:"tool_input_truncated"`
	}
	if json.Unmarshal(payload, &raw) != nil {
		return grokToolPayload{}
	}
	gp := grokToolPayload{
		tool:           cmp.Or(raw.ToolName, raw.ToolNameCamel),
		input:          raw.ToolInput,
		cwd:            raw.Cwd,
		resolvedPath:   cmp.Or(raw.ResolvedPath, raw.ResolvedPathSnake),
		inputTruncated: raw.ToolInputTruncated || raw.ToolInputTruncSnake,
	}
	if len(gp.input) == 0 {
		gp.input = raw.ToolInputCamel
	}
	return gp
}

func isGrokShellTool(tool string) bool {
	switch tool {
	case "run_terminal_command", "Shell", "Bash", "bash":
		return true
	}
	return false
}

func grokShellCommand(input map[string]any) string {
	for _, k := range []string{"command", "cmd", "CommandLine"} {
		if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func isSafeGrokManagedDispatchToolCall(gp grokToolPayload) bool {
	if !managedDispatchAllowedInHook() || !isGrokShellTool(gp.tool) {
		return false
	}
	return agent.IsSafeManagedDispatchCommandLine(grokShellCommand(gp.input))
}

func hasSensitiveGrokPath(gp grokToolPayload, roots agent.ScratchRoots, checkAncestor bool) bool {
	if rp := strings.TrimSpace(gp.resolvedPath); rp != "" {
		baseDir := toolCallBaseDir(gp.input, gp.cwd)
		if agent.IsSensitiveReadPathInDir(rp, baseDir, roots) {
			return true
		}
		if checkAncestor && agent.IsSensitiveAncestorPathInDir(rp, baseDir, roots) {
			return true
		}
	}
	return hasSensitiveToolPath(gp.input, gp.cwd, roots, checkAncestor)
}

// isSafeGrokReadOnlyToolCall 在 Grok 外部审批模式下放行安全只读工具、$POSSE_NOTES/discussions/ 草稿写入与白名单 MCP，
// 其余写文件、非只读 Shell、子 Agent 与未放行 MCP 均交由 hook.permission.hold 审批。
func isSafeGrokReadOnlyToolCall(socket string, gp grokToolPayload) bool {
	if gp.tool == "" {
		return false
	}
	roots := currentReadOnlyScratchRoots(socket)
	switch gp.tool {
	case "read_file", "hashline_read", "Read":
		return !hasSensitiveGrokPath(gp, roots, false)
	case "grep", "Grep", "list_dir", "List", "Glob", "LS", "ReadLints":
		return !hasSensitiveGrokPath(gp, roots, true)
	case "web_search", "WebSearch", "web_fetch", "WebFetch", "Fetch",
		"todo_write", "TodoWrite", "MemorySearch", "MemoryGet",
		"get_command_or_subagent_output", "Await", "AwaitShell", "TaskOutput", "WaitTasks", "Skill":
		return true
	case "write", "Write":
		target := strings.TrimSpace(gp.resolvedPath)
		if target == "" {
			for _, k := range []string{"file_path", "path", "target_file"} {
				if v, ok := gp.input[k].(string); ok && strings.TrimSpace(v) != "" {
					target = strings.TrimSpace(v)
					break
				}
			}
		}
		return agent.IsSafeDiscussionWritePath(target, roots)
	case "run_terminal_command", "Shell", "Bash", "bash":
		cmdLine := grokShellCommand(gp.input)
		return agent.IsSafeReadOnlyCommandLineWithBaseDir(cmdLine, toolCallBaseDir(gp.input, gp.cwd), roots)
	default:
		return agent.IsAllowedMCPToolCall("grok", gp.tool, gp.input, roots.AllowedMCPServers)
	}
}

// isSafeLarkToolCall 保留给现有测试与无 socket 场景使用。
func isSafeLarkToolCall(payload []byte) bool {
	return isSafeReadOnlyToolCall("", payload)
}

// isSafeReadOnlyToolCall 放行只读角色与飞书审批模式下的安全只读检查、Posse 讨论协作命令以及 $POSSE_NOTES/discussions/ 内的回复草稿写入。
func isSafeReadOnlyToolCall(socket string, payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	var p struct {
		Cwd      string `json:"cwd"`
		ToolCall struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"toolCall"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	roots := currentReadOnlyScratchRoots(socket)
	switch p.ToolCall.Name {
	case "read_file", "view_file", "view_file_outline", "view_code_item":
		return !hasSensitiveToolPath(p.ToolCall.Args, p.Cwd, roots, false)
	case "grep_search", "find_by_name", "list_dir":
		return !hasSensitiveToolPath(p.ToolCall.Args, p.Cwd, roots, true)
	case "search_web", "list_resources", "read_resource", "update_steps":
		return true
	case "write_file", "write_to_file":
		return isDiscussionNoteWrite(p.ToolCall.Args, roots)
	case "run_command":
		cmdLine, _ := p.ToolCall.Args["CommandLine"].(string)
		return agent.IsSafeReadOnlyCommandLineWithBaseDir(cmdLine, toolCallBaseDir(p.ToolCall.Args, p.Cwd), roots)
	default:
		// 显式拒绝所有写文件、子 Agent、工作流、Swarm 及未在白名单内的 MCP 工具
		return agent.IsAllowedMCPToolCall("antigravity", p.ToolCall.Name, p.ToolCall.Args, roots.AllowedMCPServers)
	}
}

// isSafeClaudeReadOnlyRequest 校验 Claude PermissionRequest 在只读角色下是否允许放行。
func isSafeClaudeReadOnlyRequest(socket string, payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	var p struct {
		Cwd       string         `json:"cwd"`
		ToolName  string         `json:"tool_name"`
		ToolInput map[string]any `json:"tool_input"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	roots := currentReadOnlyScratchRoots(socket)
	switch p.ToolName {
	case "Read":
		return !hasSensitiveToolPath(p.ToolInput, p.Cwd, roots, false)
	case "Glob", "Grep", "LS":
		return !hasSensitiveToolPath(p.ToolInput, p.Cwd, roots, true)
	case "WebFetch", "WebSearch":
		return true
	case "Write":
		target, _ := p.ToolInput["file_path"].(string)
		return agent.IsSafeDiscussionWritePath(target, roots)
	case "Bash":
		cmdLine, _ := p.ToolInput["command"].(string)
		return agent.IsSafeReadOnlyCommandLineWithBaseDir(cmdLine, toolCallBaseDir(p.ToolInput, p.Cwd), roots)
	default:
		return agent.IsAllowedMCPToolCall("claude", p.ToolName, p.ToolInput, roots.AllowedMCPServers)
	}
}

func toolCallBaseDir(args map[string]any, payloadCwd string) string {
	ws := strings.TrimSpace(payloadCwd)
	if ws == "" {
		ws = strings.TrimSpace(os.Getenv("POSSE_WORKSPACE_PATH"))
	}
	if norm, ok := agent.NormalizeLocalPath(ws); ok {
		ws = norm
	}
	for _, key := range []string{"cwd", "Cwd", "working_directory", "workingDirectory", "workdir"} {
		if v, ok := args[key].(string); ok {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if norm, nok := agent.NormalizeLocalPath(v); nok {
				v = norm
			}
			if filepath.IsAbs(v) || ws == "" {
				return v
			}
			return filepath.Clean(filepath.Join(ws, v))
		}
	}
	if ws != "" {
		return ws
	}
	wd, _ := os.Getwd()
	return wd
}

func hasSensitiveToolPath(args map[string]any, payloadCwd string, roots agent.ScratchRoots, checkAncestor bool) bool {
	baseDir := toolCallBaseDir(args, payloadCwd)
	sawTargetPath := false
	checkStr := func(s string, pathKey, targetKey bool) bool {
		if s == "" {
			return false
		}
		if targetKey {
			sawTargetPath = true
		}
		if !pathKey && !strings.ContainsAny(s, "/\\~") && !strings.Contains(s, "$HOME") && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "file:") {
			return false
		}
		if agent.IsSensitiveReadPathInDir(s, baseDir, roots) {
			return true
		}
		if checkAncestor && pathKey && agent.IsSensitiveAncestorPathInDir(s, baseDir, roots) {
			return true
		}
		return false
	}
	var walk func(v any, pathKey, targetKey bool) bool
	walk = func(v any, pathKey, targetKey bool) bool {
		switch x := v.(type) {
		case string:
			return checkStr(x, pathKey, targetKey)
		case []any:
			for _, elem := range x {
				if walk(elem, pathKey, targetKey) {
					return true
				}
			}
		case []string:
			for _, elem := range x {
				if checkStr(elem, pathKey, targetKey) {
					return true
				}
			}
		case map[string]any:
			for k, elem := range x {
				if walk(elem, isToolPathKey(k), isExplicitTargetPathKey(k)) {
					return true
				}
			}
		}
		return false
	}
	if walk(args, false, false) {
		return true
	}
	// 缺省目标路径的递归搜索/列目录工具（如 grep/list_dir/Glob/LS 不传 path）会在 baseDir 上直接扫描，需核验 baseDir 本身。
	if checkAncestor && !sawTargetPath && baseDir != "" {
		if agent.IsSensitiveReadPathInDir(baseDir, baseDir, roots) || agent.IsSensitiveAncestorPathInDir(baseDir, baseDir, roots) {
			return true
		}
	}
	return false
}

func isExplicitTargetPathKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "path", "absolutepath", "targetfile", "file", "filepath", "file_path",
		"searchpath", "searchdirectory", "directorypath", "directory", "dir",
		"root", "paths", "files":
		return true
	}
	return false
}

func isToolPathKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "path", "absolutepath", "targetfile", "file", "filepath", "file_path",
		"searchpath", "searchdirectory", "directorypath", "directory", "dir",
		"root", "pattern", "glob", "cwd", "working_directory", "workingdirectory", "workdir", "paths", "files":
		return true
	}
	return false
}

func isDiscussionNoteWrite(args map[string]any, roots agent.ScratchRoots) bool {
	target, _ := args["Path"].(string)
	if target == "" {
		target, _ = args["TargetFile"].(string)
	}
	return agent.IsSafeDiscussionWritePath(target, roots)
}

func cmdVersion(e *env, args []string) error {
	return e.emit(map[string]string{"version": daemon.Version}, func() { fmt.Fprintln(e.out, "posse", daemon.Version) })
}

// filePath 把只能是路径的参数转成绝对路径（不带斜杠的相对路径也转）。
func filePath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// absPath 把看起来像路径的参数转成绝对路径；常驻进程的工作目录与调用方不同。
// 给「项目名或路径」两可的参数用，只能是路径的用 filePath。
func absPath(p string) string {
	if p != "." && p != ".." && !strings.ContainsRune(p, filepath.Separator) {
		return p
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// splitList 拆开逗号分隔的列表（--repos a,b），去掉空项。
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
