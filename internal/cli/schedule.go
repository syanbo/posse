package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"posse/internal/store"
)

type scheduleInfo struct {
	store.Schedule
	RoleName      string             `json:"roleName,omitempty"`
	ProjectName   string             `json:"projectName,omitempty"`
	WorkspaceName string             `json:"workspaceName,omitempty"`
	UnreadCount   int                `json:"unreadCount"`
	LastRun       *store.ScheduleRun `json:"lastRun,omitempty"`
}

type scheduleDetail struct {
	scheduleInfo
	Memory string              `json:"memory,omitempty"`
	Runs   []store.ScheduleRun `json:"runs"`
}

func cmdScheduleList(e *env, args []string) error {
	if _, err := parse(flag.NewFlagSet("schedule list", flag.ContinueOnError), args); err != nil {
		return err
	}
	var list []scheduleInfo
	return e.do("schedule.list", nil, &list, func() {
		if len(list) == 0 {
			fmt.Fprintln(e.out, "no schedules")
			return
		}
		for _, s := range list {
			state := "paused"
			if s.Enabled {
				state = "enabled"
			}
			next := "-"
			if s.NextRunAt != nil {
				next = s.NextRunAt.Local().Format("01-02 15:04")
			}
			unread := ""
			if s.UnreadCount > 0 {
				unread = fmt.Sprintf("  unread=%d", s.UnreadCount)
			}
			fmt.Fprintf(e.out, "%s  %-7s  %-14s  %-11s  next=%-11s  %s%s\n",
				s.ID, state, s.Expr, s.Agent, next, s.Name, unread)
		}
	})
}

func cmdScheduleShow(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule show", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "schedule show"); err != nil {
		return err
	}
	var d scheduleDetail
	return e.do("schedule.show", map[string]any{"id": pos[0], "limit": *limit}, &d, func() {
		state := "paused"
		if d.Enabled {
			state = "enabled"
		}
		fmt.Fprintf(e.out, "%s  %s  [%s]\n", d.ID, d.Name, state)
		fmt.Fprintf(e.out, "  cron: %s  tz: %s  grace: %dm  overlap: %s  timeout: %ds\n",
			d.Expr, d.Timezone, d.GraceMinutes, d.OverlapPolicy, d.TimeoutSec)
		if d.Agent == store.ScheduleAgentShell {
			fmt.Fprintf(e.out, "  executor: shell  workspace: %s (%s, keep %d)\n",
				d.WorkspaceName, d.WorkspaceMode, d.KeepWorktrees)
		} else {
			rolePart := ""
			if d.BotID != "" {
				roleLabel := d.BotID
				if d.RoleName != "" {
					roleLabel = d.RoleName + " (" + d.BotID + ")"
				}
				rolePart = "  role: " + roleLabel
			}
			sessMode := d.SessionMode
			if sessMode == "" {
				sessMode = store.ScheduleSessionNew
			}
			sessPart := sessMode
			if sessMode == store.ScheduleSessionReuse && d.SessionRuns > 0 {
				sessPart = fmt.Sprintf("%s (runs=%d)", sessMode, d.SessionRuns)
			}
			fmt.Fprintf(e.out, "  agent: %s%s  permission: %s  session: %s  workspace: %s (%s, keep %d)\n",
				d.Agent, rolePart, d.Permission, sessPart, d.WorkspaceName, d.WorkspaceMode, d.KeepWorktrees)
		}
		if d.PrecheckCmd != "" {
			fmt.Fprintf(e.out, "  precheck: %s (timeout %ds)\n", d.PrecheckCmd, d.PrecheckSec)
		}
		if d.NextRunAt != nil {
			fmt.Fprintf(e.out, "  next run: %s\n", d.NextRunAt.Local().Format(time.RFC3339))
		}
		if len(d.Runs) > 0 {
			fmt.Fprintln(e.out, "  recent runs:")
			for _, r := range d.Runs {
				mark := " "
				if r.Unread {
					mark = "*"
				}
				fmt.Fprintf(e.out, "  %s %s  %-16s  %-8s  %s  %s\n",
					mark, r.ID, r.Status, r.TriggerKind, r.ScheduledAt.Local().Format("01-02 15:04"), r.Summary)
			}
		}
	})
}

func cmdScheduleCreate(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule create", flag.ContinueOnError)
	name := fs.String("name", "", "")
	cronExpr := fs.String("cron", "", "")
	tz := fs.String("tz", "", "")
	project := fs.String("project", "", "")
	workspace := fs.String("workspace", "", "")
	wsMode := fs.String("workspace-mode", "", "")
	sessMode := fs.String("session-mode", store.ScheduleSessionNew, "")
	baseBranch := fs.String("base", "", "")
	keepWT := fs.Int("keep-worktrees", 3, "")
	role := fs.String("role", "", "")
	ag := fs.String("agent", "", "")
	model := fs.String("model", "", "")
	effort := fs.String("effort", "", "")
	fast := fs.Bool("fast", false, "")
	noFast := fs.Bool("no-fast", false, "")
	perm := fs.String("permission", store.SchedulePermReadOnly, "")
	prompt := fs.String("prompt", "", "")
	command := fs.String("command", "", "")
	precheck := fs.String("precheck", "", "")
	preSec := fs.Int("precheck-timeout", 60, "")
	timeoutSec := fs.Int("timeout", 900, "")
	grace := fs.Int("grace", 30, "")
	overlap := fs.String("overlap", store.ScheduleOverlapSkip, "")
	noMemory := fs.Bool("no-memory", false, "")
	noDesktop := fs.Bool("no-desktop", false, "")
	noMobile := fs.Bool("no-mobile", false, "")
	larkBot := fs.String("lark-bot", "", "")
	larkChat := fs.String("lark-chat", "", "")
	enabled := fs.Bool("enabled", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *fast && *noFast {
		return fmt.Errorf("--fast and --no-fast are exclusive")
	}
	if *prompt == "" && strings.TrimSpace(*command) != "" {
		*prompt = *command
	}
	if *prompt == "" && len(pos) > 0 {
		*prompt = strings.Join(pos, " ")
	}
	if strings.TrimSpace(*name) == "" || strings.TrimSpace(*cronExpr) == "" || strings.TrimSpace(*prompt) == "" || (strings.TrimSpace(*ag) == "" && strings.TrimSpace(*role) == "") {
		return need(nil, 1, "schedule create")
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	useMem := !*noMemory
	notifyDesk := !*noDesktop
	notifyMob := !*noMobile
	params := map[string]any{
		"name":           *name,
		"enabled":        *enabled,
		"expr":           *cronExpr,
		"timezone":       *tz,
		"graceMinutes":   *grace,
		"overlapPolicy":  *overlap,
		"precheckCmd":    *precheck,
		"precheckSec":    *preSec,
		"project":        *project,
		"workspace":      *workspace,
		"sessionMode":    *sessMode,
		"baseBranch":     *baseBranch,
		"keepWorktrees":  *keepWT,
		"role":           *role,
		"agent":          *ag,
		"model":          *model,
		"effort":         *effort,
		"permission":     *perm,
		"prompt":         *prompt,
		"timeoutSec":     *timeoutSec,
		"useMemory":      useMem,
		"notifyDesktop":  notifyDesk,
		"notifyMobile":   notifyMob,
		"notifyLarkBot":  *larkBot,
		"notifyLarkChat": *larkChat,
	}
	if *fast {
		params["fast"] = true
	} else if *noFast {
		params["fast"] = false
	}
	if visited["workspace-mode"] {
		params["workspaceMode"] = *wsMode
	}
	var out scheduleInfo
	return e.do("schedule.create", params, &out, func() {
		state := "paused"
		if out.Enabled {
			state = "enabled"
		}
		fmt.Fprintf(e.out, "created schedule %s (%s) [%s]\n", out.ID, out.Name, state)
	})
}

func cmdScheduleUpdate(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule update", flag.ContinueOnError)
	name := fs.String("name", "", "")
	cronExpr := fs.String("cron", "", "")
	tz := fs.String("tz", "", "")
	workspace := fs.String("workspace", "", "")
	wsMode := fs.String("workspace-mode", "", "")
	sessMode := fs.String("session-mode", "", "")
	baseBranch := fs.String("base", "", "")
	keepWT := fs.Int("keep-worktrees", 0, "")
	role := fs.String("role", "", "")
	clearRole := fs.Bool("clear-role", false, "")
	ag := fs.String("agent", "", "")
	model := fs.String("model", "", "")
	effort := fs.String("effort", "", "")
	fast := fs.Bool("fast", false, "")
	noFast := fs.Bool("no-fast", false, "")
	perm := fs.String("permission", "", "")
	prompt := fs.String("prompt", "", "")
	command := fs.String("command", "", "")
	precheck := fs.String("precheck", "", "")
	preSec := fs.Int("precheck-timeout", 0, "")
	timeoutSec := fs.Int("timeout", 0, "")
	grace := fs.Int("grace", 0, "")
	overlap := fs.String("overlap", "", "")
	useMemory := fs.Bool("memory", false, "")
	noMemory := fs.Bool("no-memory", false, "")
	useDesktop := fs.Bool("desktop", false, "")
	noDesktop := fs.Bool("no-desktop", false, "")
	useMobile := fs.Bool("mobile", false, "")
	noMobile := fs.Bool("no-mobile", false, "")
	larkBot := fs.String("lark-bot", "", "")
	larkChat := fs.String("lark-chat", "", "")
	enabled := fs.Bool("enabled", false, "")
	disabled := fs.Bool("disabled", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "schedule update"); err != nil {
		return err
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	if visited["role"] && *clearRole {
		return fmt.Errorf("--role and --clear-role are exclusive")
	}
	if *enabled && *disabled {
		return fmt.Errorf("--enabled and --disabled are exclusive")
	}
	if *fast && *noFast {
		return fmt.Errorf("--fast and --no-fast are exclusive")
	}
	if *useMemory && *noMemory {
		return fmt.Errorf("--memory and --no-memory are exclusive")
	}
	if *useDesktop && *noDesktop {
		return fmt.Errorf("--desktop and --no-desktop are exclusive")
	}
	if *useMobile && *noMobile {
		return fmt.Errorf("--mobile and --no-mobile are exclusive")
	}
	params := map[string]any{"id": pos[0]}
	if visited["name"] {
		params["name"] = *name
	}
	if visited["cron"] {
		params["expr"] = *cronExpr
	}
	if visited["tz"] {
		params["timezone"] = *tz
	}
	if visited["workspace"] {
		params["workspace"] = *workspace
	}
	if visited["workspace-mode"] {
		params["workspaceMode"] = *wsMode
	}
	if visited["session-mode"] {
		params["sessionMode"] = *sessMode
	}
	if visited["base"] {
		params["baseBranch"] = *baseBranch
	}
	if visited["keep-worktrees"] {
		params["keepWorktrees"] = *keepWT
	}
	if *clearRole {
		params["botId"] = ""
	} else if visited["role"] {
		params["role"] = *role
	}
	if visited["agent"] {
		params["agent"] = *ag
	}
	if visited["model"] {
		params["model"] = *model
	}
	if visited["effort"] {
		params["effort"] = *effort
	}
	if *fast {
		params["fast"] = true
	} else if *noFast {
		params["fast"] = false
	}
	if visited["permission"] {
		params["permission"] = *perm
	}
	if visited["prompt"] {
		params["prompt"] = *prompt
	} else if visited["command"] {
		params["prompt"] = *command
	}
	if visited["precheck"] {
		params["precheckCmd"] = *precheck
	}
	if visited["precheck-timeout"] {
		params["precheckSec"] = *preSec
	}
	if visited["timeout"] {
		params["timeoutSec"] = *timeoutSec
	}
	if visited["grace"] {
		params["graceMinutes"] = *grace
	}
	if visited["overlap"] {
		params["overlapPolicy"] = *overlap
	}
	if *useMemory {
		params["useMemory"] = true
	} else if *noMemory {
		params["useMemory"] = false
	}
	if *useDesktop {
		params["notifyDesktop"] = true
	} else if *noDesktop {
		params["notifyDesktop"] = false
	}
	if *useMobile {
		params["notifyMobile"] = true
	} else if *noMobile {
		params["notifyMobile"] = false
	}
	if visited["lark-bot"] {
		params["notifyLarkBot"] = *larkBot
	}
	if visited["lark-chat"] {
		params["notifyLarkChat"] = *larkChat
	}
	if *enabled {
		params["enabled"] = true
	} else if *disabled {
		params["enabled"] = false
	}
	var out scheduleInfo
	return e.do("schedule.update", params, &out, func() {
		state := "paused"
		if out.Enabled {
			state = "enabled"
		}
		fmt.Fprintf(e.out, "updated schedule %s (%s) [%s]\n", out.ID, out.Name, state)
	})
}

func cmdScheduleEnable(e *env, args []string) error  { return cmdScheduleToggle(e, args, true) }
func cmdScheduleDisable(e *env, args []string) error { return cmdScheduleToggle(e, args, false) }

func cmdScheduleReorder(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("schedule reorder", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "schedule reorder"); err != nil {
		return err
	}
	var list []scheduleInfo
	return e.do("schedule.reorder", map[string]any{"schedules": pos}, &list, func() {
		fmt.Fprintf(e.out, "reordered %d schedule(s)\n", len(list))
	})
}

func cmdScheduleExport(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule export", flag.ContinueOnError)
	outFile := fs.String("o", "", "write bundle JSON to file path")
	includeMem := fs.Bool("include-memory", false, "include cross-run memory.md in the exported bundle")
	noAssets := fs.Bool("no-assets", false, "exclude referenced local skills and script files from the exported bundle")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "schedule export"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("unexpected extra argument %q (use -o <file> to write to a file)", pos[1])
	}
	var raw json.RawMessage
	if err := e.call("schedule.export", map[string]any{
		"id":            pos[0],
		"includeMemory": *includeMem,
		"autoAssets":    !*noAssets,
	}, &raw); err != nil {
		return err
	}
	pretty, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		pretty = raw
	}
	pretty = append(pretty, '\n')
	if path := strings.TrimSpace(*outFile); path != "" {
		if werr := os.WriteFile(path, pretty, 0o600); werr != nil {
			return fmt.Errorf("write %s: %w", path, werr)
		}
		return e.emit(map[string]any{"path": path}, func() {
			fmt.Fprintf(e.out, "exported schedule bundle to %s\n", path)
		})
	}
	return e.emit(raw, func() {
		_, _ = e.out.Write(pretty)
	})
}

func cmdScheduleImport(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule import", flag.ContinueOnError)
	project := fs.String("project", "", "")
	workspace := fs.String("workspace", "", "")
	name := fs.String("name", "", "")
	roleMode := fs.String("role-mode", "reuse", "")
	skillMode := fs.String("skill-mode", "bundle", "")
	noScripts := fs.Bool("no-scripts", false, "")
	enabled := fs.Bool("enabled", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "schedule import"); err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("unexpected extra argument %q", pos[1])
	}
	text, err := readSpec("", pos[0])
	if err != nil {
		return err
	}
	if len(text) > 2<<20 {
		return fmt.Errorf("schedule bundle is too large (max 2 MiB)")
	}
	var bundle json.RawMessage
	if err := json.Unmarshal([]byte(text), &bundle); err != nil {
		return fmt.Errorf("invalid bundle JSON: %w", err)
	}
	var out struct {
		Schedule         scheduleInfo `json:"schedule"`
		RoleAction       string       `json:"roleAction,omitempty"`
		RoleName         string       `json:"roleName,omitempty"`
		InstalledSkills  []string     `json:"installedSkills,omitempty"`
		ReusedSkills     []string     `json:"reusedSkills,omitempty"`
		InstalledScripts []string     `json:"installedScripts,omitempty"`
		Warnings         []string     `json:"warnings,omitempty"`
	}
	return e.do("schedule.import", map[string]any{
		"bundle":        bundle,
		"project":       *project,
		"workspace":     *workspace,
		"name":          *name,
		"roleMode":      *roleMode,
		"skillMode":     *skillMode,
		"importScripts": !*noScripts,
		"enabled":       *enabled,
	}, &out, func() {
		state := "paused"
		if out.Schedule.Enabled {
			state = "enabled"
		}
		fmt.Fprintf(e.out, "imported schedule %s (%s) [%s]\n", out.Schedule.ID, out.Schedule.Name, state)
		if out.RoleAction != "" && out.RoleName != "" {
			fmt.Fprintf(e.out, "  role: %s (%s)\n", out.RoleName, out.RoleAction)
		}
		if len(out.InstalledSkills) > 0 {
			fmt.Fprintf(e.out, "  skills installed: %s\n", strings.Join(out.InstalledSkills, ", "))
		}
		if len(out.ReusedSkills) > 0 {
			fmt.Fprintf(e.out, "  skills reused: %s\n", strings.Join(out.ReusedSkills, ", "))
		}
		if len(out.InstalledScripts) > 0 {
			fmt.Fprintf(e.out, "  scripts installed (%d):\n", len(out.InstalledScripts))
			for _, sp := range out.InstalledScripts {
				fmt.Fprintf(e.out, "    - %s\n", sp)
			}
		}
		for _, w := range out.Warnings {
			fmt.Fprintf(e.out, "  warning: %s\n", w)
		}
	})
}

func cmdScheduleToggle(e *env, args []string, enabled bool) error {
	name := "schedule disable"
	if enabled {
		name = "schedule enable"
	}
	pos, err := parse(flag.NewFlagSet(name, flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, name); err != nil {
		return err
	}
	var out scheduleInfo
	return e.do("schedule.update", map[string]any{"id": pos[0], "enabled": enabled}, &out, func() {
		state := "paused"
		if out.Enabled {
			state = "enabled"
		}
		fmt.Fprintf(e.out, "%s is now %s\n", out.ID, state)
	})
}

func cmdScheduleRun(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule run", flag.ContinueOnError)
	testRun := fs.Bool("test", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "schedule run"); err != nil {
		return err
	}
	var out store.ScheduleRun
	return e.do("schedule.run", map[string]any{"id": pos[0], "test": *testRun}, &out, func() {
		fmt.Fprintf(e.out, "triggered %s (%s) -> %s\n", out.ID, out.TriggerKind, out.Status)
	})
}

func cmdScheduleCancel(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule cancel", flag.ContinueOnError)
	runID := fs.String("run", "", "specific schedule run ID")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	rid := strings.TrimSpace(*runID)
	if rid == "" && len(pos) == 0 {
		return need(nil, 1, "schedule cancel")
	}
	if len(pos) > 1 || (rid != "" && len(pos) > 0) {
		return fmt.Errorf("usage: posse schedule cancel (<schedule> | --run RUN)")
	}
	params := map[string]any{}
	if rid != "" {
		params["runId"] = rid
	} else {
		params["id"] = pos[0]
	}
	var out struct {
		Canceled int      `json:"canceled"`
		RunIDs   []string `json:"runIds"`
	}
	return e.do("schedule.cancel", params, &out, func() {
		if out.Canceled == 0 {
			fmt.Fprintln(e.out, "no active schedule runs to cancel")
			return
		}
		fmt.Fprintf(e.out, "canceled %d run(s): %s\n", out.Canceled, strings.Join(out.RunIDs, ", "))
	})
}

func cmdScheduleRuns(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule runs", flag.ContinueOnError)
	limit := fs.Int("limit", 30, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	id := ""
	if len(pos) > 0 {
		id = pos[0]
	}
	var runs []store.ScheduleRun
	return e.do("schedule.runs", map[string]any{"id": id, "limit": *limit}, &runs, func() {
		if len(runs) == 0 {
			fmt.Fprintln(e.out, "no runs")
			return
		}
		for _, r := range runs {
			fmt.Fprintf(e.out, "%s  %s  %-16s  %-8s  %s  %s\n",
				r.ID, r.ScheduleID, r.Status, r.TriggerKind, r.ScheduledAt.Local().Format("01-02 15:04"), r.Summary)
		}
	})
}

func cmdScheduleRm(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("schedule rm", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "schedule rm"); err != nil {
		return err
	}
	return e.do("schedule.delete", map[string]any{"id": pos[0]}, nil, func() {
		fmt.Fprintf(e.out, "deleted schedule %s\n", pos[0])
	})
}

func cmdScheduleMemoryWrite(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule memory-write", flag.ContinueOnError)
	body := fs.String("body", "", "")
	bodyFile := fs.String("body-file", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	text := *body
	if *bodyFile != "" {
		var rerr error
		text, rerr = readSpec("", *bodyFile)
		if rerr != nil {
			return rerr
		}
	} else if text == "" && len(pos) > 0 {
		text = strings.Join(pos, " ")
	}
	var out map[string]any
	return e.do("schedule.memoryWrite", map[string]any{"caller": caller(), "body": text}, &out, func() {
		fmt.Fprintln(e.out, "updated schedule memory")
	})
}

func cmdScheduleLarkTargets(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("schedule lark-targets", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse schedule lark-targets")
	}
	var targets []struct {
		BotID   string `json:"botId"`
		BotName string `json:"botName"`
		ChatID  string `json:"chatId"`
		Label   string `json:"label"`
	}
	return e.do("schedule.larkTargets", nil, &targets, func() {
		if len(targets) == 0 {
			fmt.Fprintln(e.out, "no Feishu targets configured")
			return
		}
		for _, t := range targets {
			fmt.Fprintf(e.out, "%s  %s  %s\n", t.BotID, t.ChatID, t.Label)
		}
	})
}

func cmdScheduleMarkRead(e *env, args []string) error {
	fs := flag.NewFlagSet("schedule mark-read", flag.ContinueOnError)
	runID := fs.String("run", "", "specific schedule run ID")
	unread := fs.Bool("unread", false, "mark the specified run as unread")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	rid := strings.TrimSpace(*runID)
	if rid == "" && len(pos) == 0 {
		return need(nil, 1, "schedule mark-read")
	}
	if len(pos) > 1 || (rid != "" && len(pos) > 0) {
		return fmt.Errorf("usage: posse schedule mark-read (<schedule> | --run RUN [--unread])")
	}
	if *unread && rid == "" {
		return fmt.Errorf("--unread requires --run <runId>")
	}
	params := map[string]any{}
	if rid != "" {
		params["runId"] = rid
		if *unread {
			params["unread"] = true
		}
	} else {
		params["id"] = pos[0]
	}
	var out map[string]bool
	return e.do("schedule.markRead", params, &out, func() {
		if *unread {
			fmt.Fprintf(e.out, "marked run %s unread\n", rid)
			return
		}
		if rid != "" {
			fmt.Fprintf(e.out, "marked run %s read\n", rid)
			return
		}
		fmt.Fprintf(e.out, "marked schedule %s read\n", pos[0])
	})
}
