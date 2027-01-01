package cli

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/store"
	"posse/internal/winkfold"
)

// 讨论（docs/features/discussions.md）：用户在讨论里 @ 成员发请求；成员的专用 worker 用
// posse discussion read 领取请求、posse task done --execution 汇报完整回复。

type discussionInfo struct {
	Key, LocalID, Title, Description, ProjectName, Status string
	MsgSeq                                                int64
	CreatedAt                                             time.Time
	Summary, SummaryBy                                    string
	SummarySeq                                            int64
}

type discSummary struct {
	discussionInfo
	Last *struct {
		Seq        int64
		AuthorName string
		Body       string
	}
	Questions, Active, Pending, Members int
}

type discMember struct {
	ID, Name, Agent, Model, Effort, WorkspaceLabel, TaskID, Worker, Paused, Owner string
	RemovedAt                                                                     *time.Time
}

type discTargetRef struct {
	ID, Name, Execution string
}

type discMsg struct {
	ID, Kind, AuthorName, AuthorAgent, AuthorID, Body, Quote, Target, TargetName, Execution, Question, Outcome string
	Seq                                                                                                        int64
	Targets                                                                                                    []discTargetRef
	Attachments                                                                                                []struct{ Name, Path string }
	Choices                                                                                                    []string
	Multi                                                                                                      bool
	KeyAt                                                                                                      *time.Time
	CreatedAt                                                                                                  time.Time
}

func (m discMsg) targetList() []discTargetRef {
	if len(m.Targets) > 0 {
		return m.Targets
	}
	if m.Target != "" || m.TargetName != "" {
		return []discTargetRef{{ID: m.Target, Name: m.TargetName, Execution: m.Execution}}
	}
	return nil
}

type discExec struct {
	ID, Member, Message, State, Reason, TaskID, Worker, Agent, WorkspaceLabel string
}

func discKey(pos []string, name string) (string, error) {
	if len(pos) == 0 {
		if d := os.Getenv("POSSE_DISCUSSION"); d != "" {
			return d, nil
		}
		return "", need(pos, 1, name)
	}
	return pos[0], nil
}

func cmdDiscussionList(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion list", flag.ContinueOnError)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var r struct{ Items []discSummary }
	return e.do("discussion.list", nil, &r, func() {
		if len(r.Items) == 0 {
			fmt.Fprintln(e.out, "no discussions")
			return
		}
		w := e.table()
		fmt.Fprintln(w, "DISCUSSION\tSTATUS\tPROJECT\tMEMBERS\tRUNNING\tQUEUED\tQUESTIONS\tTITLE")
		for _, d := range r.Items {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%s\n", d.Key, d.Status, d.ProjectName, d.Members, d.Active, d.Pending, d.Questions, d.Title)
		}
		w.Flush()
	})
}

func cmdDiscussionShow(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion show", flag.ContinueOnError)
	limit := fs.Int("limit", 30, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	key, err := discKey(pos, "discussion show")
	if err != nil {
		return err
	}
	var v struct {
		Discussion discussionInfo
		Members    []discMember
		Messages   []discMsg
		Executions []discExec
		More       bool
	}
	return e.do("discussion.show", map[string]any{"discussion": key, "limit": *limit}, &v, func() {
		fmt.Fprintf(e.out, "%s  %s  %s\ntitle: %s\n", v.Discussion.Key, v.Discussion.Status, v.Discussion.ProjectName, v.Discussion.Title)
		if v.Discussion.Description != "" {
			fmt.Fprintf(e.out, "description: %s\n", v.Discussion.Description)
		}
		if v.Discussion.Summary != "" {
			fmt.Fprintf(e.out, "summary: by %s, up to #%d (posse discussion summary %s)\n", v.Discussion.SummaryBy, v.Discussion.SummarySeq, v.Discussion.Key)
		}
		fmt.Fprintln(e.out, "\nmembers:")
		for _, m := range v.Members {
			state := ""
			if m.RemovedAt != nil {
				state = " (removed)"
			} else if m.Paused != "" {
				state = " (paused: " + m.Paused + ")"
			}
			fmt.Fprintf(e.out, "  %s  %s  %s  %s%s\n", m.ID, m.Name, m.Agent, m.WorkspaceLabel, state)
		}
		execs := map[string]discExec{}
		for _, x := range v.Executions {
			execs[x.ID] = x
		}
		answered := map[string]bool{}
		for _, m := range v.Messages {
			if m.Kind == "answer" {
				answered[m.Question] = true
			}
		}
		fmt.Fprintln(e.out, "\nmessages:")
		if v.More {
			fmt.Fprintln(e.out, "  (earlier messages: posse discussion read "+v.Discussion.Key+" --from 1)")
		}
		for _, m := range v.Messages {
			who := discAuthor(m)
			line := fmt.Sprintf("  #%d %s %s", m.Seq, m.CreatedAt.Format("15:04"), who)
			ts := m.targetList()
			if len(ts) > 0 {
				var names []string
				for _, t := range ts {
					names = append(names, "@"+t.Name)
				}
				line += " → " + strings.Join(names, ", ")
			}
			if m.KeyAt != nil {
				line += " [key]"
			}
			if m.Kind == "user" || m.Kind == "delegate" {
				for _, t := range ts {
					if x, ok := execs[t.Execution]; ok {
						if len(ts) > 1 {
							line += fmt.Sprintf(" [@%s %s %s]", t.Name, x.ID, x.State)
						} else {
							line += fmt.Sprintf(" [%s %s]", x.ID, x.State)
						}
					}
				}
			}
			fmt.Fprintf(e.out, "%s (%s)\n%s\n", line, m.ID, indent2(m.Body, "    "))
			if len(m.Choices) > 0 && m.Multi {
				fmt.Fprintf(e.out, "    (multi-select)\n")
			}
			for i, c := range m.Choices {
				fmt.Fprintf(e.out, "    %d. %s\n", i+1, c)
			}
			if x, ok := execs[m.Execution]; ok && m.Kind == "question" && x.State == "waiting" && !answered[m.Question] {
				fmt.Fprintf(e.out, "    answer with: posse discussion answer %s \"<answer>\"\n", m.ID)
			}
			for _, a := range m.Attachments {
				fmt.Fprintf(e.out, "    attachment: %s\n", a.Name)
			}
		}
	})
}

func discAuthor(m discMsg) string {
	switch m.Kind {
	case "reply":
		s := m.AuthorName + " replied"
		if m.Outcome == "failed" {
			s += " (failed)"
		}
		return s
	case "question":
		return m.AuthorName + " asked"
	case "answer":
		if m.AuthorName != "" {
			return m.AuthorName + " answered"
		}
		return "you answered"
	}
	if m.AuthorName != "" {
		return m.AuthorName
	}
	return "you"
}

func cmdDiscussionUpdateMember(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion update-member", flag.ContinueOnError)
	for _, f := range []string{"name", "agent", "model", "effort", "workspace", "worktree"} {
		fs.String(f, "", "")
	}
	applyNow := fs.Bool("apply-now", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion update-member"); err != nil {
		return err
	}
	var m discMember
	params := map[string]any{"member": pos[0], "applyNow": *applyNow, "caller": caller()}
	// 只带给了的旗标：没给的由常驻进程沿用原值
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "apply-now" {
			params[f.Name] = f.Value.String()
		}
	})
	return e.do("discussion.member.update", params, &m, func() {
		fmt.Fprintf(e.out, "updated %s (%s) in %s\n", m.Name, m.Agent, m.WorkspaceLabel)
		if m.TaskID != "" {
			fmt.Fprintln(e.out, "its current worker keeps the old settings; pass --apply-now to restart it")
		}
	})
}

func cmdDiscussionIsolate(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion isolate", flag.ContinueOnError)
	worktree := fs.String("worktree", "", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion isolate"); err != nil {
		return err
	}
	var m discMember
	return e.do("discussion.isolate", map[string]any{"caller": caller(), "execution": pos[0], "worktree": *worktree}, &m, func() {
		fmt.Fprintf(e.out, "%s now works in %s; the request runs there\n", m.Name, m.WorkspaceLabel)
	})
}

func cmdDiscussionRestart(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion restart", flag.ContinueOnError)
	fresh := fs.Bool("fresh", false, "clear saved native agent context without archiving the discussion")
	force := fs.Bool("force", false, "stop active or queued requests before restarting (with --fresh)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion restart"); err != nil {
		return err
	}
	target := strings.TrimSpace(pos[0])
	if *fresh {
		params := map[string]any{"caller": caller(), "force": *force}
		if strings.HasPrefix(target, "mb_") || strings.HasPrefix(target, "dmb_") {
			params["member"] = target
		} else {
			params["discussion"] = target
		}
		var out struct {
			Discussion string `json:"discussion"`
			Restarted  int    `json:"restarted"`
			Stopped    int    `json:"stopped"`
		}
		return e.do("discussion.restart_session", params, &out, func() {
			fmt.Fprintf(e.out, "restarted %d session(s) in %s (stopped %d request(s)); discussion kept active\n", out.Restarted, out.Discussion, out.Stopped)
		})
	}
	return e.do("discussion.member.restart", map[string]any{"caller": caller(), "member": target}, nil, func() {
		fmt.Fprintf(e.out, "restarting %s; its queued requests continue in a new worker\n", target)
	})
}

func cmdDiscussionPost(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion post", flag.ContinueOnError)
	to := fs.String("to", "", "")
	quote := fs.String("quote", "", "")
	client := fs.String("client-id", "", "")
	var attach multiFlag
	fs.Var(&attach, "attach", "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	// 只发附件时可以没有正文
	if err := need(pos, 1, "discussion post"); err != nil || len(pos) < 2 && len(attach) == 0 {
		return need(pos, 2, "discussion post")
	}
	var atts []map[string]string
	for _, a := range attach {
		abs, err := filepath.Abs(a)
		if err != nil {
			return err
		}
		atts = append(atts, map[string]string{"path": abs})
	}
	var r struct {
		Message    discMsg
		Execution  *discExec
		Executions []discExec
		Duplicate  bool
	}
	params := map[string]any{"discussion": pos[0], "body": strings.Join(pos[1:], " "), "quote": *quote, "clientId": *client, "attachments": atts, "caller": caller()}
	if target := strings.TrimSpace(*to); target != "" {
		params["target"] = target
	}
	return e.do("discussion.post", params, &r, func() {
		if r.Duplicate {
			fmt.Fprintf(e.out, "already sent as #%d (%s)\n", r.Message.Seq, r.Message.ID)
		} else {
			fmt.Fprintf(e.out, "posted #%d (%s)\n", r.Message.Seq, r.Message.ID)
		}
		names := map[string]string{}
		for _, t := range r.Message.targetList() {
			names[t.ID] = t.Name
		}
		xs := r.Executions
		if len(xs) == 0 && r.Execution != nil {
			xs = []discExec{*r.Execution}
		}
		for _, x := range xs {
			name := cmp.Or(names[x.Member], r.Message.TargetName, x.Member)
			fmt.Fprintf(e.out, "request %s to @%s is %s\n", x.ID, name, x.State)
		}
	})
}

func cmdDiscussionAnswer(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion answer", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "discussion answer"); err != nil {
		return err
	}
	return e.do("discussion.answer", map[string]any{"caller": caller(), "question": pos[0], "body": strings.Join(pos[1:], " ")}, nil, func() {
		fmt.Fprintf(e.out, "answered %s\n", pos[0])
	})
}

// cmdDiscussionRead 是 worker 领取这一轮的请求和上下文；输出之后才确认接收，确认丢了下次重读同一页。
// 不带 --execution 时按消息序号补读讨论（不算接收）。
func cmdDiscussionRead(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion read", flag.ContinueOnError)
	exec := fs.String("execution", "", "")
	cursor := fs.Int("cursor", 0, "")
	from := fs.Int64("from", 0, "")
	to := fs.Int64("to", 0, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *exec == "" {
		key, err := discKey(pos, "discussion read")
		if err != nil {
			return err
		}
		var r struct {
			Text       string
			Next, Last int64
		}
		return e.do("discussion.read", map[string]any{"discussion": key, "from": *from, "to": *to, "caller": caller()}, &r, func() {
			fmt.Fprint(e.out, r.Text)
			if r.Next > 0 {
				fmt.Fprintf(e.out, "\n(more: posse discussion read %s --from %d --to %d)\n", key, r.Next, max(*to, r.Last))
			}
		})
	}
	var page struct {
		Execution       string
		Text            string
		From, To, Total int
		Complete        bool
	}
	if err := e.do("discussion.read", map[string]any{"execution": *exec, "cursor": *cursor, "caller": caller()}, &page, func() {
		fmt.Fprint(e.out, page.Text)
		if !strings.HasSuffix(page.Text, "\n") {
			fmt.Fprintln(e.out)
		}
		if page.Complete {
			fmt.Fprintf(e.out, "[context complete: %d bytes]\n", page.Total)
		} else {
			fmt.Fprintf(e.out, "[context continues: bytes %d-%d of %d; read the rest with: posse discussion read --execution %s --cursor %d]\n",
				page.From, page.To, page.Total, page.Execution, page.To)
		}
	}); err != nil {
		return err
	}
	// 输出之后才确认：确认只说明这一页交到了 agent 手里
	if err := e.call("discussion.ack", map[string]any{"execution": *exec, "from": page.From, "to": page.To, "caller": caller()}, nil); err != nil {
		fmt.Fprintf(e.errOut, "posse: could not confirm receipt (%v); run the same command again\n", err)
		return err
	}
	return nil
}

// cmdDiscussionSummarize 是 worker 在自己的一轮里保存讨论摘要。
func cmdDiscussionSummarize(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion summarize", flag.ContinueOnError)
	exec := fs.String("execution", "", "")
	body := fs.String("body", "", "")
	bodyFile := fs.String("body-file", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if *bodyFile != "" {
		text, err := readSpec("", *bodyFile)
		if err != nil {
			return err
		}
		*body = text
	}
	var d discussionInfo
	return e.do("discussion.summarize", map[string]any{"execution": *exec, "body": *body, "caller": caller()}, &d, func() {
		fmt.Fprintf(e.out, "summary saved for %s; now report this request with posse task done\n", d.Key)
	})
}

func cmdDiscussionSummary(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion summary", flag.ContinueOnError)
	clear := fs.Bool("clear", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	key, err := discKey(pos, "discussion summary")
	if err != nil {
		return err
	}
	if *clear {
		return e.do("discussion.summary.clear", map[string]any{"discussion": key, "caller": caller()}, nil, func() {
			fmt.Fprintln(e.out, "summary removed")
		})
	}
	var v struct{ Discussion discussionInfo }
	return e.do("discussion.show", map[string]any{"discussion": key, "limit": 1}, &v, func() {
		if v.Discussion.Summary == "" {
			fmt.Fprintln(e.out, "no summary yet; ask a member to summarize the discussion")
			return
		}
		fmt.Fprintf(e.out, "by %s, up to #%d\n\n%s\n", v.Discussion.SummaryBy, v.Discussion.SummarySeq, v.Discussion.Summary)
	})
}

func cmdDiscussionPending(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion pending", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	var r struct {
		Task, Discussion, Execution, State string
		Read                               bool
	}
	return e.do("discussion.pending", map[string]any{"task": first(pos), "caller": caller()}, &r, func() {
		if r.Execution == "" {
			fmt.Fprintf(e.out, "no request in progress for task %s; wait at the prompt for the next one\n", r.Task)
			return
		}
		fmt.Fprintf(e.out, "task %s, execution %s (%s)\n", r.Task, r.Execution, r.State)
		if !r.Read {
			fmt.Fprintf(e.out, "read it with: posse discussion read --execution %s\n", r.Execution)
		}
		fmt.Fprintf(e.out, "report with: posse task done %s --execution %s --body-file <file>\n", r.Task, r.Execution)
	})
}

func cmdDiscussionArchive(e *env, args []string) error { return discArchive(e, args, true) }
func cmdDiscussionRestore(e *env, args []string) error { return discArchive(e, args, false) }

func discArchive(e *env, args []string, archived bool) error {
	name := "discussion archive"
	if !archived {
		name = "discussion restore"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, name); err != nil {
		return err
	}
	var d discussionInfo
	return e.do("discussion.archive", map[string]any{"caller": caller(), "discussion": pos[0], "archived": archived}, &d, func() {
		fmt.Fprintf(e.out, "%s is %s\n", d.Key, d.Status)
	})
}

func cmdDiscussionSearch(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion search", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "discussion search"); err != nil {
		return err
	}
	var hits []discMsg
	return e.do("discussion.search", map[string]any{"discussion": pos[0], "query": strings.Join(pos[1:], " ")}, &hits, func() {
		if len(hits) == 0 {
			fmt.Fprintln(e.out, "no matches")
			return
		}
		for _, m := range hits {
			fmt.Fprintf(e.out, "#%d %s %s: %s\n", m.Seq, m.CreatedAt.Format("01-02 15:04"), discAuthor(m), firstLineOf(m.Body, 100))
		}
	})
}

func firstLineOf(s string, n int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(line); len(r) > n {
		return string(r[:n]) + "…"
	}
	return line
}

func cmdDiscussionKey(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion key", flag.ContinueOnError)
	off := fs.Bool("off", false, "")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion key"); err != nil {
		return err
	}
	return e.do("discussion.key", map[string]any{"caller": caller(), "message": pos[0], "on": !*off}, nil, func() {
		if *off {
			fmt.Fprintf(e.out, "%s is no longer a key message\n", pos[0])
		} else {
			fmt.Fprintf(e.out, "marked %s as a key message\n", pos[0])
		}
	})
}

// discExecCmd 是对一轮执行的操作：cancel、stop、retry、confirm。
func discExecCmd(method, verb string) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		fs := flag.NewFlagSet("discussion "+verb, flag.ContinueOnError)
		pos, err := parse(fs, args)
		if err != nil {
			return err
		}
		if err := need(pos, 1, "discussion "+verb); err != nil {
			return err
		}
		var x discExec
		return e.do(method, map[string]any{"caller": caller(), "execution": pos[0]}, &x, func() {
			fmt.Fprintf(e.out, "%s: %s\n", x.ID, x.State)
		})
	}
}

type profileOut struct {
	ID, Name, Avatar string
	Rev              int64
}

func formatProfileAvatar(avatar string) string {
	if avatar == "" {
		return "none"
	}
	if strings.HasPrefix(avatar, winkfold.RefPrefix) {
		return avatar
	}
	if len(avatar) > 12 {
		if r := []rune(avatar); len(r) > 12 {
			return string(r[:12])
		}
	}
	return avatar
}

func printProfile(e *env, r profileOut) {
	fmt.Fprintf(e.out, "name %s, avatar %s (fingerprint %s)\n", r.Name, formatProfileAvatar(r.Avatar), r.ID)
}

func cmdProfile(e *env, args []string) error {
	fs := flag.NewFlagSet("profile", flag.ContinueOnError)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var r profileOut
	return e.do("profile.get", nil, &r, func() { printProfile(e, r) })
}

func cmdProfileSet(e *env, args []string) error {
	fs := flag.NewFlagSet("profile set", flag.ContinueOnError)
	name := fs.String("name", "", "")
	avatar := fs.String("avatar", "", "")
	noAvatar := fs.Bool("no-avatar", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	params := map[string]any{"caller": caller()}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
		if f.Name == "name" {
			params["name"] = *name
		}
	})
	if visited["avatar"] && *noAvatar {
		return fmt.Errorf("--avatar and --no-avatar cannot be used together")
	}
	if !visited["name"] && !visited["avatar"] && !*noAvatar {
		return fmt.Errorf("nothing to change: pass --name, --avatar or --no-avatar")
	}
	if visited["avatar"] {
		trimmed := strings.TrimSpace(*avatar)
		if trimmed == "" {
			return fmt.Errorf("--avatar cannot be empty; pass an image path, a wf:<pack>/<slug> ref, or --no-avatar")
		}
		if strings.HasPrefix(trimmed, winkfold.RefPrefix) {
			params["avatar"] = trimmed
		} else {
			params["path"] = filePath(*avatar)
		}
	}
	params["remove"] = *noAvatar
	var r profileOut
	return e.do("profile.set", params, &r, func() { printProfile(e, r) })
}

// cmdDiscussionUpdate 修改讨论标题/描述/工作区；discussion.update 要求必传非空 title，
// 未显式传 --title 或 --description 时先拉取当前值写回，避免被清空（并发写入以最后一次为准）。
func cmdDiscussionUpdate(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion update", flag.ContinueOnError)
	title := fs.String("title", "", "new discussion title")
	desc := fs.String("description", "", "new discussion description")
	ws := fs.String("workspace", "", "workspace ID or name (bot 1:1 chats only)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	key, err := discKey(pos, "discussion update")
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["title"] && !set["description"] && !set["workspace"] {
		return fmt.Errorf("nothing to change: pass --title, --description or --workspace")
	}
	nextTitle := *title
	nextDesc := *desc
	if !set["title"] || !set["description"] {
		var cur struct {
			Discussion discussionInfo `json:"discussion"`
		}
		if err := e.call("discussion.show", map[string]any{"discussion": key, "limit": 1}, &cur); err != nil {
			return err
		}
		if !set["title"] {
			nextTitle = cur.Discussion.Title
		}
		if !set["description"] {
			nextDesc = cur.Discussion.Description
		}
	}
	var updated discussionInfo
	return e.do("discussion.update", map[string]any{
		"discussion":  key,
		"title":       nextTitle,
		"description": nextDesc,
		"workspace":   strings.TrimSpace(*ws),
		"caller":      caller(),
	}, &updated, func() {
		fmt.Fprintf(e.out, "updated discussion %s (%s)\n", updated.Key, updated.Title)
	})
}

func cmdDiscussionInterrupt(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion interrupt", flag.ContinueOnError)
	prev := fs.String("prev", "", "optional previous execution ID to interrupt")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion interrupt"); err != nil {
		return err
	}
	var x discExec
	return e.do("discussion.interrupt_prev", map[string]any{
		"execution": pos[0],
		"prevExec":  strings.TrimSpace(*prev),
		"caller":    caller(),
	}, &x, func() {
		fmt.Fprintf(e.out, "interrupted predecessor for %s (state=%s)\n", x.ID, x.State)
	})
}

func cmdDiscussionReorder(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion reorder", flag.ContinueOnError)
	member := fs.String("member", "", "member ID (optional for bot 1:1 chats)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "discussion reorder"); err != nil {
		return err
	}
	var out struct {
		Executions []discExec `json:"executions"`
	}
	return e.do("discussion.queue.reorder", map[string]any{
		"discussion": pos[0],
		"member":     strings.TrimSpace(*member),
		"executions": pos[1:],
		"caller":     caller(),
	}, &out, func() {
		fmt.Fprintf(e.out, "reordered %d queued execution(s)\n", len(out.Executions))
	})
}

func cmdDiscussionTrace(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("discussion trace", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion trace"); err != nil {
		return err
	}
	var tr store.ExecTrace
	return e.do("discussion.execution.trace", map[string]any{"execution": pos[0]}, &tr, func() {
		fmt.Fprintf(e.out, "execution: %s  agent=%s  events=%d  finalized=%v\n", tr.ExecID, dash(tr.Agent), tr.EventCount, tr.Finalized)
		if tr.Summary.Tools > 0 {
			fmt.Fprintf(e.out, "tools:     %d\n", tr.Summary.Tools)
		}
	})
}

func cmdDiscussionPermission(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion permission", flag.ContinueOnError)
	allow := fs.Bool("allow", false, "allow this tool call once")
	allowSession := fs.Bool("allow-session", false, "allow this rule for the rest of the session")
	allowRound := fs.Bool("allow-round", false, "allow this rule for the current round")
	deny := fs.Bool("deny", false, "deny this tool call")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion permission"); err != nil {
		return err
	}
	chosen := 0
	behavior := ""
	if *allow {
		chosen++
		behavior = "allow"
	}
	if *allowSession {
		chosen++
		behavior = "allow_session"
	}
	if *allowRound {
		chosen++
		behavior = "allow_round"
	}
	if *deny {
		chosen++
		behavior = "deny"
	}
	if chosen != 1 {
		return fmt.Errorf("specify exactly one of --allow, --allow-session, --allow-round, or --deny")
	}
	var out struct {
		Decided  bool `json:"decided"`
		Resolved *struct {
			ID       string `json:"id"`
			Behavior string `json:"behavior"`
			Source   string `json:"source"`
		} `json:"resolved,omitempty"`
	}
	return e.do("discussion.permission.decide", map[string]any{
		"permId":   pos[0],
		"behavior": behavior,
		"caller":   caller(),
	}, &out, func() {
		if out.Decided {
			fmt.Fprintf(e.out, "decided %s: %s\n", pos[0], behavior)
			return
		}
		if out.Resolved != nil {
			fmt.Fprintf(e.out, "%s already resolved (%s via %s)\n", pos[0], out.Resolved.Behavior, out.Resolved.Source)
			return
		}
		fmt.Fprintf(e.out, "%s not pending\n", pos[0])
	})
}

func cmdDiscussionAttachments(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("discussion attachments", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	key, err := discKey(pos, "discussion attachments")
	if err != nil {
		return err
	}
	var out struct {
		Dir   string `json:"dir"`
		Items []struct {
			store.Attachment
			Abs    string `json:"abs"`
			Exists bool   `json:"exists"`
		} `json:"items"`
	}
	return e.do("discussion.attachments", map[string]any{"discussion": key}, &out, func() {
		if out.Dir != "" {
			fmt.Fprintf(e.out, "dir: %s\n", out.Dir)
		}
		if len(out.Items) == 0 {
			fmt.Fprintln(e.out, "no attachments")
			return
		}
		tw := e.table()
		fmt.Fprintln(tw, "ID\tNAME\tSIZE\tEXISTS\tPATH")
		for _, it := range out.Items {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%v\t%s\n", it.ID, it.Name, it.Size, it.Exists, it.Abs)
		}
		_ = tw.Flush()
	})
}

type discQueueSnapshotOut struct {
	Discussion       string                    `json:"discussion"`
	Item             *store.DiscQueuedMessage  `json:"item,omitempty"`
	Duplicate        bool                      `json:"duplicate,omitempty"`
	RecalledToken    string                    `json:"recalledToken,omitempty"`
	Message          *discMsg                  `json:"message,omitempty"`
	Execution        *discExec                 `json:"execution,omitempty"`
	QueuedDrafts     []store.DiscQueuedMessage `json:"queuedDrafts"`
	QueuePaused      bool                      `json:"queuePaused,omitempty"`
	QueuePauseReason string                    `json:"queuePauseReason,omitempty"`
	QueuePauseError  string                    `json:"queuePauseError,omitempty"`
}

func printDiscQueueSnapshot(e *env, out discQueueSnapshotOut) {
	status := "active"
	if out.QueuePaused {
		status = "paused"
		if out.QueuePauseReason != "" {
			status += " (" + out.QueuePauseReason + ")"
		}
	}
	fmt.Fprintf(e.out, "discussion %s queue: %s, %d draft(s)\n", out.Discussion, status, len(out.QueuedDrafts))
	for _, d := range out.QueuedDrafts {
		firstLine, _, _ := strings.Cut(strings.TrimSpace(d.Body), "\n")
		fmt.Fprintf(e.out, "  %s  %s\n", d.ID, firstLine)
	}
}

func cmdDiscussionQueueEnqueue(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion queue enqueue", flag.ContinueOnError)
	to := fs.String("to", "", "target member ID or name")
	quote := fs.String("quote", "", "quoted message ID")
	clientID := fs.String("client-id", "", "optional idempotency client ID")
	syncLark := fs.Bool("sync-lark", false, "sync promoted message to bound Feishu chat")
	var attach multiFlag
	fs.Var(&attach, "attach", "attachment file path (repeatable)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "discussion queue enqueue"); err != nil || (len(pos) < 2 && len(attach) == 0) {
		return need(pos, 2, "discussion queue enqueue")
	}
	var atts []map[string]string
	for _, a := range attach {
		abs, aerr := filepath.Abs(a)
		if aerr != nil {
			return aerr
		}
		atts = append(atts, map[string]string{"path": abs})
	}
	params := map[string]any{
		"discussion":  pos[0],
		"body":        strings.Join(pos[1:], " "),
		"quote":       strings.TrimSpace(*quote),
		"clientId":    strings.TrimSpace(*clientID),
		"attachments": atts,
		"syncToLark":  *syncLark,
		"caller":      caller(),
	}
	if target := strings.TrimSpace(*to); target != "" {
		params["target"] = target
	}
	var out discQueueSnapshotOut
	return e.do("discussion.queue.enqueue", params, &out, func() {
		printDiscQueueSnapshot(e, out)
	})
}

func cmdDiscussionQueueRecall(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("discussion queue recall", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "discussion queue recall"); err != nil {
		return err
	}
	var out discQueueSnapshotOut
	return e.do("discussion.queue.recall", map[string]any{
		"discussion": pos[0],
		"id":         pos[1],
		"caller":     caller(),
	}, &out, func() {
		if out.RecalledToken != "" {
			fmt.Fprintf(e.out, "recalled %s (token=%s)\n", pos[1], out.RecalledToken)
		}
		printDiscQueueSnapshot(e, out)
	})
}

func cmdDiscussionQueueRm(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion queue rm", flag.ContinueOnError)
	attID := fs.String("attachment", "", "remove only one attachment ID from the queued item")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "discussion queue rm"); err != nil {
		return err
	}
	params := map[string]any{
		"discussion": pos[0],
		"id":         pos[1],
		"caller":     caller(),
	}
	if v := strings.TrimSpace(*attID); v != "" {
		params["attachmentId"] = v
	}
	var out discQueueSnapshotOut
	return e.do("discussion.queue.remove", params, &out, func() {
		printDiscQueueSnapshot(e, out)
	})
}

func cmdDiscussionQueueSendNow(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("discussion queue send-now", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "discussion queue send-now"); err != nil {
		return err
	}
	var out discQueueSnapshotOut
	return e.do("discussion.queue.sendNow", map[string]any{
		"discussion": pos[0],
		"id":         pos[1],
		"caller":     caller(),
	}, &out, func() {
		if out.Message != nil {
			fmt.Fprintf(e.out, "promoted #%d (%s)\n", out.Message.Seq, out.Message.ID)
		}
		printDiscQueueSnapshot(e, out)
	})
}

func cmdDiscussionQueueResume(e *env, args []string) error {
	pos, err := parse(flag.NewFlagSet("discussion queue resume", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	key, err := discKey(pos, "discussion queue resume")
	if err != nil {
		return err
	}
	var out discQueueSnapshotOut
	return e.do("discussion.queue.resume", map[string]any{
		"discussion": key,
		"caller":     caller(),
	}, &out, func() {
		printDiscQueueSnapshot(e, out)
	})
}

type discWaitCursorOut struct {
	MsgSeq   int64            `json:"msgSeq"`
	Rev      int64            `json:"rev"`
	ExecRevs map[string]int64 `json:"execRevs,omitempty"`
}

type discWaitOut struct {
	Discussion  string            `json:"discussion"`
	Matched     string            `json:"matched"`
	Messages    []discMsg         `json:"messages,omitempty"`
	Executions  []discExec        `json:"executions,omitempty"`
	Permissions []permRequestOut  `json:"permissions,omitempty"`
	Cursor      discWaitCursorOut `json:"cursor"`
}

func printDiscWait(out io.Writer, r discWaitOut) {
	fmt.Fprintf(out, "discussion %s matched=%s (msgSeq=%d rev=%d)\n", r.Discussion, r.Matched, r.Cursor.MsgSeq, r.Cursor.Rev)
	for _, p := range r.Permissions {
		fmt.Fprintf(out, "  permission %s (%s %s): %s\n", p.ID, p.Agent, p.Tool, p.Summary)
	}
	for _, m := range r.Messages {
		fmt.Fprintf(out, "  #%d [%s] %s: %s\n", m.Seq, m.Kind, m.AuthorName, strings.TrimSpace(m.Body))
	}
	for _, x := range r.Executions {
		fmt.Fprintf(out, "  exec %s state=%s member=%s\n", x.ID, x.State, x.Member)
	}
}

func cmdDiscussionWait(e *env, args []string) error {
	fs := flag.NewFlagSet("discussion wait", flag.ContinueOnError)
	var execs multiFlag
	fs.Var(&execs, "exec", "execution ID to track (repeatable)")
	root := fs.String("root", "", "root execution ID (tracks entire chained mention tree)")
	afterSeq := fs.Int64("after-seq", 0, "only consider messages after this sequence number")
	until := fs.String("until", "", "condition: reply|question|permission|settled")
	timeout := fs.Duration("timeout", 10*time.Minute, "wait timeout")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	key, err := discKey(pos, "discussion wait")
	if err != nil {
		return err
	}
	params := map[string]any{
		"discussion": key,
		"afterSeq":   *afterSeq,
		"until":      strings.TrimSpace(*until),
		"root":       strings.TrimSpace(*root),
		"timeoutMs":  timeout.Milliseconds(),
	}
	if len(execs) > 0 {
		params["executions"] = []string(execs)
	}
	var res discWaitOut
	return e.doWait("discussion.wait", params, &res, func() { printDiscWait(e.out, res) })
}
