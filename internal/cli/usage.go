package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	plan "posse/internal/usage"
)

type usageStatusOut struct {
	Usages     []plan.Usage `json:"usages"`
	CodexError string       `json:"codexError"`
	Off        bool         `json:"off,omitempty"`
	CursorOff  bool         `json:"cursorOff,omitempty"`
	CodexOff   bool         `json:"codexOff,omitempty"`
}

func printUsageStatus(out io.Writer, st usageStatusOut) {
	if st.CodexError != "" {
		fmt.Fprintln(out, "codex usage refresh failed:", st.CodexError)
	}
	if len(st.Usages) == 0 {
		fmt.Fprintln(out, "no usage yet: it updates as Claude, Codex, Grok or Antigravity run in Posse")
		return
	}
	now := time.Now()
	for _, u := range st.Usages {
		head := u.Agent
		var meta []string
		if u.Plan != "" {
			meta = append(meta, u.Plan)
		}
		if u.Account != "" {
			meta = append(meta, u.Account)
		}
		if len(meta) > 0 {
			head += " (" + strings.Join(meta, ", ") + ")"
		}
		fmt.Fprintf(out, "%s, as of %s ago\n", head, now.Sub(time.UnixMilli(u.UpdatedAt)).Round(time.Minute))
		for _, w := range u.Windows {
			name := windowName(w.Minutes)
			if w.Name != "" {
				name = w.Name + " " + name
			}
			if w.Unknown {
				fmt.Fprintf(out, "  %-10s awaiting update\n", name)
				continue
			}
			line := fmt.Sprintf("  %-10s %3.0f%% used", name, w.Percent)
			if w.ResetsAt > 0 {
				line += ", resets " + time.UnixMilli(w.ResetsAt).Local().Format("Jan 2 15:04")
			}
			fmt.Fprintln(out, line)
		}
		if u.OnDemand != nil {
			fmt.Fprintf(out, "  on-demand    $%.2f\n", u.OnDemand.Used/100)
		}
		if u.Resets != nil {
			fmt.Fprintf(out, "  reset credits %d\n", u.Resets.Count)
		}
		if u.AICredits != nil {
			fmt.Fprintf(out, "  AI credits   %d remaining\n", u.AICredits.Remaining)
		}
	}
}

func cmdUsage(e *env, args []string) error {
	var st usageStatusOut
	return e.do("usage.get", nil, &st, func() { printUsageStatus(e.out, st) })
}

func cmdUsageRefresh(e *env, args []string) error {
	fs := flag.NewFlagSet("usage refresh", flag.ContinueOnError)
	agentName := fs.String("agent", "", "optional agent to refresh (codex)")
	noForce := fs.Bool("no-force", false, "skip forced refresh when cache is still fresh")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse usage refresh [--agent codex] [--no-force]")
	}
	force := !*noForce
	params := map[string]any{"agent": strings.TrimSpace(*agentName), "force": force}
	var st usageStatusOut
	return e.do("usage.refresh", params, &st, func() { printUsageStatus(e.out, st) })
}

func cmdUsageSet(e *env, args []string) error {
	fs := flag.NewFlagSet("usage set", flag.ContinueOnError)
	enable := fs.Bool("enable", false, "enable plan usage tracking")
	disable := fs.Bool("disable", false, "disable plan usage tracking")
	grokCloud := fs.String("grok-cloud", "", "enable or disable online Grok usage queries (true|false)")
	codex := fs.String("codex", "", "enable or disable online Codex usage queries (true|false)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse usage set [--enable|--disable] [--grok-cloud true|false] [--codex true|false]")
	}
	if *enable && *disable {
		return fmt.Errorf("--enable and --disable cannot be used together")
	}
	params := map[string]any{}
	if *enable {
		params["off"] = false
	}
	if *disable {
		params["off"] = true
	}
	if strings.TrimSpace(*grokCloud) != "" {
		b, perr := parseConfigBool("grok-cloud", *grokCloud)
		if perr != nil {
			return perr
		}
		params["cursorOff"] = !b
	}
	if strings.TrimSpace(*codex) != "" {
		b, perr := parseConfigBool("codex", *codex)
		if perr != nil {
			return perr
		}
		params["codexOff"] = !b
	}
	if len(params) == 0 {
		return fmt.Errorf("nothing to change: pass --enable, --disable, --grok-cloud, or --codex")
	}
	var st usageStatusOut
	return e.do("usage.set", params, &st, func() {
		fmt.Fprintf(e.out, "usage: enabled=%v  grokCloud=%v  codex=%v\n", !st.Off, !st.CursorOff, !st.CodexOff)
	})
}

func windowName(minutes int) string {
	switch {
	case minutes == 0:
		return "period"
	case minutes%(24*60) == 0:
		return fmt.Sprintf("%dd", minutes/(24*60))
	case minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	}
	return fmt.Sprintf("%dd", (minutes+12*60)/(24*60))
}

// cmdUsageReport 把 Claude statusLine 的输入转给常驻进程，不输出。
// 用户自己配了 statusLine 时，可以在自己的脚本里把输入原样交给它。
func cmdUsageReport(e *env, args []string) error {
	payload, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	reportUsage(e, payload)
	return nil
}

// cmdStatusline 是 posse 注入给 Claude 的 statusLine：把用量转给常驻进程，自己不输出。
// --settings 会盖掉项目和用户配的 statusLine，这里按 Claude 的顺序（项目优先）替它跑一遍，输出原样交回。
func cmdStatusline(e *env, args []string) error {
	payload, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	reportUsage(e, payload)
	cmd, dir := projectStatusLine(payload)
	if cmd == "" {
		cmd = userStatusLine()
	}
	if cmd != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
		c.Dir, c.Stdin, c.Stdout, c.Stderr = dir, bytes.NewReader(payload), e.out, e.errOut
		c.Run()
	}
	return nil
}

func cmdAntigravityStatusline(e *env, args []string) error {
	at := time.Now()
	payload, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	if terminal := os.Getenv("POSSE_TERMINAL_ID"); terminal != "" && json.Valid(payload) {
		socket := os.Getenv("POSSE_SOCKET")
		if socket == "" {
			socket = e.socket
		}
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		_ = rpc.Call(ctx, socket, "statusline.antigravity", map[string]any{
			"terminal": terminal, "at": at, "payload": json.RawMessage(payload),
		}, nil)
		cancel()
	}
	var original string
	switch {
	case len(args) == 2 && args[0] == "--":
		original = args[1]
	case len(args) == 1 && args[0] == "--user":
		raw, _ := agent.AntigravityUserStatusLine()
		var line agent.AntigravityStatusLine
		if json.Unmarshal(raw, &line) == nil && (line.Enabled == nil || *line.Enabled) && !strings.Contains(line.Command, " statusline antigravity") {
			original = line.Command
		}
	}
	if original == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", original)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(payload), e.out, e.errOut
	return cmd.Run()
}

// reportUsage 只在有用量、上下文或模型信息时发，从不拉起常驻进程：它由 Claude 同步调用，不能拖慢状态行。
func reportUsage(e *env, payload []byte) {
	if !json.Valid(payload) || (!bytes.Contains(payload, []byte(`"rate_limits"`)) && !bytes.Contains(payload, []byte(`"context_window"`)) && !bytes.Contains(payload, []byte(`"model"`))) {
		return
	}
	socket := os.Getenv("POSSE_SOCKET")
	if socket == "" {
		socket = e.socket
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	params := map[string]any{"agent": "claude", "payload": json.RawMessage(payload)}
	if terminal := os.Getenv("POSSE_TERMINAL_ID"); terminal != "" {
		params["terminal"] = terminal
	}
	rpc.Call(ctx, socket, "usage.report", params, nil)
}

// userStatusLine 是用户级设置里配的 statusLine 命令，在 Claude 的工作目录里跑。
func userStatusLine() string {
	sl, _ := agent.UserStatusLine()
	cmd, _ := sl["command"].(string)
	if isPosseStatusLine(cmd) {
		return ""
	}
	return cmd
}

// isPosseStatusLine 认出 posse 自己的 statusline，替用户跑命令时不再调回来。
func isPosseStatusLine(cmd string) bool {
	return strings.HasSuffix(strings.TrimSpace(cmd), " statusline")
}

// projectStatusLine 找项目里配的 statusLine：本地设置优先，和 Claude 的顺序一样。
func projectStatusLine(payload []byte) (cmd, dir string) {
	var in struct {
		Cwd       string `json:"cwd"`
		Workspace struct {
			ProjectDir string `json:"project_dir"`
		} `json:"workspace"`
	}
	json.Unmarshal(payload, &in)
	dir = in.Workspace.ProjectDir
	if dir == "" {
		dir = in.Cwd
	}
	if dir == "" {
		return "", ""
	}
	for _, name := range []string{"settings.local.json", "settings.json"} {
		b, err := os.ReadFile(filepath.Join(dir, ".claude", name))
		if err != nil {
			continue
		}
		var s struct {
			StatusLine *struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"statusLine"`
		}
		if json.Unmarshal(b, &s) == nil && s.StatusLine != nil && s.StatusLine.Command != "" &&
			!isPosseStatusLine(s.StatusLine.Command) {
			return s.StatusLine.Command, dir
		}
	}
	return "", ""
}
