package history

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ChatTask 是从会话日志中提取出的单条后台任务记录（后台命令、守护进程、定时器、子代理等）。
type ChatTask struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`   // shell | daemon | cron | subagent | monitor | unknown
	Status      string `json:"status"` // running | completed | failed | stopped
	Command     string `json:"command,omitempty"`
	Description string `json:"description,omitempty"`
	StartedAtMs int64  `json:"startedAtMs,omitempty"`
	EndedAtMs   int64  `json:"endedAtMs,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
}

const (
	chatTaskMaxItems = 128
	chatTaskCmdLimit = 600
)

var (
	agyBgStartRe      = regexp.MustCompile(`(?m)^Tool is running as a background task(?: with task id:\s*([^\s\r\n"']+))?$`)
	agyTaskDescRe     = regexp.MustCompile(`(?m)^Task Description:\s*(.+)$`)
	agyTaskDoneRe     = regexp.MustCompile(`Task id "([^"]+)" finished with result:`)
	agySenderMsgRe    = regexp.MustCompile(`\[Message\]\s+timestamp=\S+\s+sender=([^\s\r\n]+)`)
	agyTaskCancelRe   = regexp.MustCompile(`Task "([^"]+)" (?:cancelled|canceled|killed|stopped)\.`)
	agySubagentIDRe   = regexp.MustCompile(`"conversationId"\s*:\s*"([^"]+)"`)
	agyExitCodeRe     = regexp.MustCompile(`Command exited with code (-?\d+)\.`)
	agyAllStoppedRe   = regexp.MustCompile(`All your (?:subagents and )?background tasks have been stopped`)
	claudeTaskIDRe    = regexp.MustCompile(`(?i)(?:task[_\s-]?id|shell[_\s-]?id|bash[_\s-]?id|background[_\s-]?task[_\s-]?id|id)\s*[:=]\s*"?([A-Za-z0-9_.:/-]+)"?`)
	claudeNotifIDRe   = regexp.MustCompile(`<task-id>\s*([^<\s]+)\s*</task-id>`)
	claudeNotifStatRe = regexp.MustCompile(`<status>\s*([^<\s]+)\s*</status>`)
	claudeNotifSumRe  = regexp.MustCompile(`(?s)<summary>\s*(.*?)\s*</summary>`)
)

// ChatTaskScanner 以会话为单位增量扫描 transcript，维护全会话周期内启动过的后台任务状态，
// 避免长驻进程（如早期启动的 dev server）在多轮对话后滑出尾页窗口。
type ChatTaskScanner struct {
	agent   string
	path    string
	fi      os.FileInfo
	offset  int64
	lastStp int
	hasStp  bool
	agyFull *antigravityFull

	order      []string
	tasks      map[string]*ChatTask
	agyCalls   map[int]agyPendingCall
	agyOneShot map[string]bool
	clUses     map[string]claudePendingUse
}

type agyPendingCall struct {
	name        string
	kind        string
	command     string
	description string
	oneShot     bool
}

type claudePendingUse struct {
	kind        string
	command     string
	description string
	startedAtMs int64
	taskID      string
}

// NewChatTaskScanner 创建指定 Agent 与会话日志路径的增量后台任务扫描器。
func NewChatTaskScanner(agentName, path string) *ChatTaskScanner {
	return &ChatTaskScanner{
		agent:      agentName,
		path:       path,
		tasks:      map[string]*ChatTask{},
		agyCalls:   map[int]agyPendingCall{},
		agyOneShot: map[string]bool{},
		clUses:     map[string]claudePendingUse{},
	}
}

// Reset 切换到新 Agent 或新会话日志文件时清空既有状态。
func (s *ChatTaskScanner) Reset(agentName, path string) {
	s.agent = agentName
	s.path = path
	s.fi = nil
	s.offset = 0
	s.lastStp = 0
	s.hasStp = false
	s.agyFull = nil
	s.order = nil
	s.tasks = map[string]*ChatTask{}
	s.agyCalls = map[int]agyPendingCall{}
	s.agyOneShot = map[string]bool{}
	s.clUses = map[string]claudePendingUse{}
}

// Path 返回当前跟踪的日志文件路径。
func (s *ChatTaskScanner) Path() string { return s.path }

// Sync 增量读取 transcript 新增完整行；若文件被替换、截断或 step_index 回退，自动非递归重扫当前活跃分支。
func (s *ChatTaskScanner) Sync(path string) error {
	if path != "" && path != s.path {
		s.Reset(s.agent, path)
	}
	if s.path == "" || (s.agent != "antigravity" && s.agent != "claude" && s.agent != "grok") {
		return nil
	}
	if strings.HasSuffix(s.path, ".zst") {
		return nil
	}
	fi, err := os.Stat(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.IsDir() {
		return nil
	}
	// 无字节增量且仍是同一文件、修改时间未变时直接跳过读取，避免 350ms 轮询带来多余 IO。
	if s.fi != nil && os.SameFile(s.fi, fi) && fi.Size() == s.offset && s.fi.ModTime().Equal(fi.ModTime()) {
		return nil
	}
	if s.fi != nil && (!os.SameFile(s.fi, fi) || fi.Size() < s.offset || (fi.Size() == s.offset && !s.fi.ModTime().Equal(fi.ModTime()))) {
		s.Reset(s.agent, s.path)
	}

	return s.readFromOffset(fi)
}

func (s *ChatTaskScanner) readFromOffset(fi os.FileInfo) error {
	// Antigravity 初次全量扫描直接走活跃分支过滤，天然兼容历史发生过追加式分支回退的 transcript。
	if s.agent == "antigravity" && s.offset == 0 {
		return s.rescanAntigravity(fi)
	}

	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()

	start := s.offset
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return err
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	complete, next, ok := trimCompleteLines(b, start)
	if !ok {
		return nil
	}

	if s.agent == "antigravity" && s.agyFull == nil {
		s.agyFull = &antigravityFull{path: s.path}
	}

	for len(complete) > 0 {
		i := bytes.IndexByte(complete, '\n')
		line := complete
		if i >= 0 {
			line = complete[:i]
			complete = complete[i+1:]
		} else {
			complete = nil
		}
		trimmed := bytes.TrimRight(line, "\r")
		if len(trimmed) == 0 {
			continue
		}
		if s.agent == "antigravity" {
			if step, hasStep := antigravityStepIndex(trimmed); hasStep {
				if s.hasStp && step <= s.lastStp {
					// Antigravity 追加式分支回退：非递归全量过滤活跃分支并重放，避免无限递归。
					return s.rescanAntigravity(fi)
				}
				s.lastStp = step
				s.hasStp = true
			}
			s.scanAntigravityLine(trimmed)
		} else {
			s.scanClaudeLine(trimmed)
		}
	}
	s.offset = next
	s.fi = fi
	return nil
}

// rescanAntigravity 非递归全量扫描 Antigravity 日志：
// 参考 ReadChatTailBudget 从尾到头按 step_index 严格递增筛出当前活跃分支，丢弃已被回退废弃分支中的任务。
func (s *ChatTaskScanner) rescanAntigravity(fi os.FileInfo) error {
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	complete, next, ok := trimCompleteLines(b, 0)
	if !ok {
		s.Reset(s.agent, s.path)
		s.fi = fi
		return nil
	}

	rawLines := splitTrimmedLines(complete)
	active := make([][]byte, 0, len(rawLines))
	floor := math.MaxInt
	for i := len(rawLines) - 1; i >= 0; i-- {
		line := rawLines[i]
		if step, hasStep := antigravityStepIndex(line); hasStep {
			if step >= floor {
				continue
			}
			floor = step
		}
		active = append(active, line)
	}
	slices.Reverse(active)

	s.Reset(s.agent, s.path)
	s.agyFull = &antigravityFull{path: s.path}
	for _, line := range active {
		if step, hasStep := antigravityStepIndex(line); hasStep {
			s.lastStp = step
			s.hasStp = true
		}
		s.scanAntigravityLine(line)
	}
	s.offset = next
	s.fi = fi
	return nil
}

func trimCompleteLines(b []byte, start int64) (complete []byte, next int64, ok bool) {
	if len(b) == 0 {
		return nil, start, false
	}
	complete = b
	next = start + int64(len(b))
	if b[len(b)-1] != '\n' {
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			complete = b[:i+1]
			next = start + int64(i+1)
		} else {
			return nil, start, false
		}
	}
	return complete, next, true
}

func splitTrimmedLines(complete []byte) [][]byte {
	var lines [][]byte
	for len(complete) > 0 {
		i := bytes.IndexByte(complete, '\n')
		line := complete
		if i >= 0 {
			line = complete[:i]
			complete = complete[i+1:]
		} else {
			complete = nil
		}
		trimmed := bytes.TrimRight(line, "\r")
		if len(trimmed) > 0 {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

// Snapshot 返回当前任务快照（运行中排前，其次按启动时间倒序），调用方可安全修改返回切片。
func (s *ChatTaskScanner) Snapshot() []ChatTask {
	if len(s.order) == 0 {
		return nil
	}
	out := make([]ChatTask, 0, len(s.order))
	for _, id := range s.order {
		if t := s.tasks[id]; t != nil {
			cp := *t
			if t.ExitCode != nil {
				code := *t.ExitCode
				cp.ExitCode = &code
			}
			out = append(out, cp)
		}
	}
	slices.SortStableFunc(out, compareChatTasks)
	if len(out) > chatTaskMaxItems {
		out = out[:chatTaskMaxItems]
	}
	return out
}

func compareChatTasks(a, b ChatTask) int {
	ar := a.Status == "running"
	br := b.Status == "running"
	if ar != br {
		if ar {
			return -1
		}
		return 1
	}
	if a.StartedAtMs != b.StartedAtMs {
		if a.StartedAtMs > b.StartedAtMs {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func (s *ChatTaskScanner) upsert(t ChatTask) {
	id := strings.TrimSpace(t.ID)
	if id == "" {
		return
	}
	t.ID = id
	t.Command = clipTaskText(t.Command)
	t.Description = clipTaskText(t.Description)
	if t.Kind == "" {
		t.Kind = "shell"
	}
	if t.Status == "" {
		t.Status = "running"
	}
	if cur, ok := s.tasks[id]; ok {
		if t.Kind != "" && (cur.Kind == "" || cur.Kind == "unknown" || cur.Kind == "shell" && t.Kind != "shell") {
			cur.Kind = t.Kind
		}
		if t.Command != "" {
			cur.Command = t.Command
		}
		if t.Description != "" {
			cur.Description = t.Description
		}
		if t.StartedAtMs > 0 && cur.StartedAtMs == 0 {
			cur.StartedAtMs = t.StartedAtMs
		}
		if t.EndedAtMs > 0 {
			cur.EndedAtMs = t.EndedAtMs
		}
		if t.ExitCode != nil {
			code := *t.ExitCode
			cur.ExitCode = &code
		}
		if t.Status != "" {
			cur.Status = t.Status
		}
		return
	}
	cp := t
	if t.ExitCode != nil {
		code := *t.ExitCode
		cp.ExitCode = &code
	}
	s.tasks[id] = &cp
	s.order = append(s.order, id)
}

func (s *ChatTaskScanner) markStatus(id, status string, endedAtMs int64, exitCode *int) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	cur, ok := s.tasks[id]
	if !ok {
		return
	}
	cur.Status = status
	if endedAtMs > 0 {
		cur.EndedAtMs = endedAtMs
	}
	if exitCode != nil {
		code := *exitCode
		cur.ExitCode = &code
	}
}

func (s *ChatTaskScanner) stopAllRunning(endedAtMs int64, kindFilter string) {
	for _, t := range s.tasks {
		if t.Status != "running" {
			continue
		}
		if kindFilter != "" && t.Kind != kindFilter {
			continue
		}
		t.Status = "stopped"
		if endedAtMs > 0 && t.EndedAtMs == 0 {
			t.EndedAtMs = endedAtMs
		}
	}
}

func (s *ChatTaskScanner) scanAntigravityLine(raw []byte) {
	isPlanner := bytes.Contains(raw, []byte(`"PLANNER_RESPONSE"`))
	isGeneric := bytes.Contains(raw, []byte(`"GENERIC"`))
	isSystem := bytes.Contains(raw, []byte(`"SYSTEM_MESSAGE"`))
	if !isPlanner && !isGeneric && !isSystem {
		return
	}
	if s.agyFull != nil && bytes.Contains(raw, []byte(`"truncated_fields"`)) {
		if isSystem ||
			bytes.Contains(raw, []byte("run_command")) ||
			bytes.Contains(raw, []byte("schedule")) ||
			bytes.Contains(raw, []byte("invoke_subagent")) ||
			bytes.Contains(raw, []byte("run_workflow")) ||
			bytes.Contains(raw, []byte("manage_task")) ||
			bytes.Contains(raw, []byte("manage_subagents")) ||
			bytes.Contains(raw, []byte("background task")) {
			raw = s.agyFull.line(raw)
		}
	}
	var r antigravityRecord
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	atMs := parseTime(r.Created)
	if atMs < 0 {
		atMs = 0
	}
	switch r.Type {
	case "PLANNER_RESPONSE":
		// agy 每次 PLANNER_RESPONSE 的第 i 个工具调用结果落在 step_index = r.Step + 1 + i（见 UsageScanner）。
		clear(s.agyCalls)
		for i, call := range r.ToolCalls {
			args := decodeJSONMap(antigravityArgs(call.Args))
			resultStep := r.Step + 1 + i
			switch call.Name {
			case "run_command":
				kind := "shell"
				if jsonBool(args["IsDaemon"]) {
					kind = "daemon"
				}
				cmd := jsonStr(args["CommandLine"])
				desc := jsonStr(args["toolSummary"])
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name, kind: kind, command: cmd, description: desc}
			case "schedule":
				cmd := formatAgySchedule(args)
				oneShot := jsonStr(args["CronExpression"]) == ""
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name, kind: "cron", command: cmd, description: jsonStr(args["Prompt"]), oneShot: oneShot}
			case "run_workflow":
				desc := jsonStr(args["Description"])
				cmd := cmp.Or(desc, jsonStr(args["ScriptPath"]), "workflow")
				// Antigravity 将 run_workflow 计入 statusLine 的 task_count 而非 subagents，归入 shell 桶保持对账一致。
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name, kind: "shell", command: cmd, description: desc}
			case "send_message":
				if rec := jsonStr(args["Recipient"]); rec != "" {
					if cur, ok := s.tasks[rec]; ok && cur.Kind == "subagent" {
						cur.Status = "running"
						cur.EndedAtMs = 0
					}
				}
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name}
			case "invoke_subagent":
				role := jsonStr(args["Role"])
				typ := jsonStr(args["TypeName"])
				prompt := jsonStr(args["Prompt"])
				label := cmp.Or(role, typ)
				cmd := label
				if prompt != "" {
					if cmd != "" {
						cmd += " · " + prompt
					} else {
						cmd = prompt
					}
				}
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name, kind: "subagent", command: cmd, description: label}
			case "manage_task":
				action := strings.ToLower(jsonStr(args["Action"]))
				tid := jsonStr(args["TaskId"])
				if action == "kill" && tid != "" {
					s.markStatus(tid, "stopped", atMs, nil)
				}
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name}
			case "manage_subagents":
				action := strings.ToLower(jsonStr(args["Action"]))
				switch action {
				case "kill_all":
					s.stopAllRunning(atMs, "subagent")
				case "kill":
					for _, cid := range jsonStrSlice(args["ConversationIds"]) {
						s.markStatus(cid, "stopped", atMs, nil)
					}
				}
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name}
			default:
				s.agyCalls[resultStep] = agyPendingCall{name: call.Name}
			}
		}

	case "GENERIC":
		pending := s.agyCalls[r.Step]
		delete(s.agyCalls, r.Step)
		if r.Content == "" {
			return
		}
		// 仅对 run_command / schedule / run_workflow 的后台运行结果建任务，防止 read_file 或同步命令输出中的字面文本伪造幽灵任务。
		if (pending.name == "run_command" || pending.name == "schedule" || pending.name == "run_workflow") &&
			(r.Status == "RUNNING" || (r.Status == "" && !strings.Contains(r.Content, "Command exited with code "))) {
			if m := agyBgStartRe.FindStringSubmatch(r.Content); len(m) > 0 {
				id := ""
				if len(m) > 1 {
					id = strings.TrimSpace(m[1])
				}
				if id == "" {
					id = "step-" + strconv.Itoa(r.Step)
				}
				descLine := ""
				if dm := agyTaskDescRe.FindStringSubmatch(r.Content); len(dm) > 1 {
					descLine = strings.TrimSpace(dm[1])
				}
				kind := pending.kind
				if kind == "" {
					if strings.HasPrefix(descLine, "Timer:") || strings.HasPrefix(descLine, "Cron:") {
						kind = "cron"
					} else {
						kind = "shell"
					}
				}
				if kind == "cron" && (pending.oneShot || strings.HasPrefix(descLine, "Timer:")) {
					s.agyOneShot[id] = true
				}
				cmd := cmp.Or(pending.command, descLine)
				desc := pending.description
				if desc == cmd {
					desc = ""
				}
				s.upsert(ChatTask{
					ID:          id,
					Kind:        kind,
					Status:      "running",
					Command:     cmd,
					Description: desc,
					StartedAtMs: atMs,
				})
				return
			}
		}
		if pending.name == "invoke_subagent" && strings.Contains(r.Content, "conversationId") {
			if sm := agySubagentIDRe.FindStringSubmatch(r.Content); len(sm) > 1 {
				s.upsert(ChatTask{
					ID:          sm[1],
					Kind:        "subagent",
					Status:      "running",
					Command:     pending.command,
					Description: pending.description,
					StartedAtMs: atMs,
				})
				return
			}
		}
		if pending.name == "manage_task" || pending.name == "" {
			for _, cm := range agyTaskCancelRe.FindAllStringSubmatch(r.Content, -1) {
				if len(cm) > 1 {
					s.markStatus(cm[1], "stopped", atMs, nil)
				}
			}
		}

	case "SYSTEM_MESSAGE":
		if r.Source != "SYSTEM" || r.Content == "" {
			return
		}
		if agyAllStoppedRe.MatchString(r.Content) {
			s.stopAllRunning(atMs, "")
		}
		matches := agyTaskDoneRe.FindAllStringSubmatchIndex(r.Content, -1)
		for i, loc := range matches {
			if len(loc) < 4 {
				continue
			}
			id := strings.TrimSpace(r.Content[loc[2]:loc[3]])
			segEnd := len(r.Content)
			if i+1 < len(matches) {
				segEnd = matches[i+1][0]
			}
			seg := r.Content[loc[1]:segEnd]
			status := "completed"
			var exitPtr *int
			if em := agyExitCodeRe.FindStringSubmatch(seg); len(em) > 1 {
				if code, err := strconv.Atoi(em[1]); err == nil {
					exitPtr = &code
					if code != 0 {
						status = "failed"
					}
				}
			} else {
				// 仅按结果首行判断取消/终止，避免任务输出或提示词里偶发 "killed" 误判正常完成的定时器。
				head := strings.ToLower(firstLines(seg, 3))
				if strings.Contains(head, "was cancelled") || strings.Contains(head, "was canceled") ||
					strings.Contains(head, "was killed") || strings.Contains(head, "task cancelled") ||
					strings.Contains(head, "task canceled") {
					status = "stopped"
				}
			}
			s.markStatus(id, status, atMs, exitPtr)
		}
		// Antigravity 一次性 schedule 定时器到期与 invoke_subagent 汇报完成均以 [Message] sender=<id> 投递，
		// 不会带 Task id "..." finished with result:；在此及时收口，周期 cron 保持运行直到显式取消。
		for _, sm := range agySenderMsgRe.FindAllStringSubmatch(r.Content, -1) {
			if len(sm) < 2 {
				continue
			}
			senderID := strings.TrimSpace(sm[1])
			cur, ok := s.tasks[senderID]
			if !ok {
				continue
			}
			if cur.Kind == "subagent" {
				// 复用子代理二次回报时即便扫描器先前已标 completed，也需推进 EndedAtMs 防止旧 statusLine 误复活。
				s.markStatus(senderID, "completed", atMs, nil)
				continue
			}
			if cur.Status == "running" && cur.Kind == "cron" && s.agyOneShot[senderID] {
				s.markStatus(senderID, "completed", atMs, nil)
			}
		}
	}
}

func firstLines(s string, n int) string {
	s = strings.TrimLeft(s, "\r\n ")
	if n <= 0 || s == "" {
		return ""
	}
	idx := 0
	for i := 0; i < n; i++ {
		nl := strings.IndexByte(s[idx:], '\n')
		if nl < 0 {
			return s
		}
		idx += nl + 1
	}
	return s[:idx]
}

func (s *ChatTaskScanner) scanClaudeLine(raw []byte) {
	if !bytes.Contains(raw, []byte("run_in_background")) &&
		!bytes.Contains(raw, []byte("TaskStop")) &&
		!bytes.Contains(raw, []byte("KillShell")) &&
		!bytes.Contains(raw, []byte("CronCreate")) &&
		!bytes.Contains(raw, []byte("CronDelete")) &&
		!bytes.Contains(raw, []byte("Monitor")) &&
		!bytes.Contains(raw, []byte("task-notification")) &&
		!bytes.Contains(raw, []byte("tool_result")) {
		return
	}
	var rec struct {
		Type        string `json:"type"`
		Timestamp   string `json:"timestamp"`
		IsSidechain bool   `json:"isSidechain"`
		Message     struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &rec) != nil || rec.IsSidechain {
		return
	}
	atMs := parseTime(rec.Timestamp)
	if atMs < 0 {
		atMs = 0
	}

	// content 可能是纯字符串（含 <task-notification>）或块数组。
	var textContent string
	if json.Unmarshal(rec.Message.Content, &textContent) == nil {
		s.parseClaudeTaskNotification(textContent, atMs)
		return
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
		Text      string          `json:"text"`
	}
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.Contains(b.Text, "<task-notification>") {
				s.parseClaudeTaskNotification(b.Text, atMs)
			}
		case "tool_use":
			in := decodeJSONMap(b.Input)
			switch b.Name {
			case "Bash":
				if jsonBool(in["run_in_background"]) {
					s.clUses[b.ID] = claudePendingUse{
						kind:        "shell",
						command:     jsonStr(in["command"]),
						description: jsonStr(in["description"]),
						startedAtMs: atMs,
					}
				}
			case "Agent", "Task":
				if jsonBool(in["run_in_background"]) {
					desc := jsonStr(in["description"])
					prompt := jsonStr(in["prompt"])
					cmd := cmp.Or(desc, prompt)
					s.clUses[b.ID] = claudePendingUse{
						kind:        "subagent",
						command:     cmd,
						description: jsonStr(in["subagent_type"]),
						startedAtMs: atMs,
					}
				}
			case "Monitor":
				s.clUses[b.ID] = claudePendingUse{
					kind:        "monitor",
					command:     cmp.Or(jsonStr(in["command"]), jsonStr(in["description"])),
					description: jsonStr(in["description"]),
					startedAtMs: atMs,
				}
			case "CronCreate":
				cronExpr := jsonStr(in["cron"])
				prompt := jsonStr(in["prompt"])
				cmd := prompt
				if cronExpr != "" {
					if cmd != "" {
						cmd = cronExpr + " · " + cmd
					} else {
						cmd = cronExpr
					}
				}
				s.clUses[b.ID] = claudePendingUse{
					kind:        "cron",
					command:     cmd,
					startedAtMs: atMs,
				}
			case "TaskStop", "KillShell", "CronDelete":
				tid := cmp.Or(jsonStr(in["task_id"]), jsonStr(in["shell_id"]), jsonStr(in["id"]))
				if tid != "" {
					s.markStatus(tid, "stopped", atMs, nil)
				}
			}
		case "tool_result":
			txt := extractRawText(b.Content)
			if strings.Contains(txt, "<task-notification>") {
				s.parseClaudeTaskNotification(txt, atMs)
			}
			use, ok := s.clUses[b.ToolUseID]
			if !ok {
				continue
			}
			delete(s.clUses, b.ToolUseID)
			if b.IsError {
				continue
			}
			tid := extractClaudeTaskID(txt)
			if tid == "" {
				tid = b.ToolUseID
			}
			s.upsert(ChatTask{
				ID:          tid,
				Kind:        use.kind,
				Status:      "running",
				Command:     use.command,
				Description: use.description,
				StartedAtMs: cmp.Or(use.startedAtMs, atMs),
			})
		}
	}
}

func (s *ChatTaskScanner) parseClaudeTaskNotification(text string, atMs int64) {
	if !strings.Contains(text, "<task-notification>") {
		return
	}
	idM := claudeNotifIDRe.FindStringSubmatch(text)
	if len(idM) < 2 {
		return
	}
	id := strings.TrimSpace(idM[1])
	status := "completed"
	if stM := claudeNotifStatRe.FindStringSubmatch(text); len(stM) > 1 {
		switch strings.ToLower(strings.TrimSpace(stM[1])) {
		case "failed", "error":
			status = "failed"
		case "killed", "stopped", "cancelled", "canceled":
			status = "stopped"
		default:
			status = "completed"
		}
	}
	if _, exists := s.tasks[id]; !exists {
		summary := ""
		if sm := claudeNotifSumRe.FindStringSubmatch(text); len(sm) > 1 {
			summary = strings.TrimSpace(sm[1])
		}
		if summary != "" {
			s.upsert(ChatTask{ID: id, Kind: "shell", Status: status, Command: summary, EndedAtMs: atMs})
		}
		return
	}
	s.markStatus(id, status, atMs, nil)
}

func extractClaudeTaskID(txt string) string {
	txt = strings.TrimSpace(txt)
	if txt == "" {
		return ""
	}
	if strings.HasPrefix(txt, "{") {
		m := decodeJSONMap(json.RawMessage(txt))
		if id := cmp.Or(jsonStr(m["task_id"]), jsonStr(m["shell_id"]), jsonStr(m["agent_id"]), jsonStr(m["id"])); id != "" {
			return id
		}
	}
	if m := claudeTaskIDRe.FindStringSubmatch(txt); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func formatAgySchedule(args map[string]any) string {
	cron := jsonStr(args["CronExpression"])
	prompt := jsonStr(args["Prompt"])
	if cron != "" {
		if prompt != "" {
			return cron + " · " + prompt
		}
		return cron
	}
	var dur int
	switch v := args["DurationSeconds"].(type) {
	case float64:
		dur = int(v)
	case string:
		dur, _ = strconv.Atoi(strings.TrimSpace(v))
	}
	prefix := ""
	if dur > 0 {
		prefix = strconv.Itoa(dur) + "s"
	}
	if prefix != "" && prompt != "" {
		return prefix + " · " + prompt
	}
	return cmp.Or(prompt, prefix)
}

func decodeJSONMap(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func jsonStr(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func jsonBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true")
	default:
		return false
	}
}

func jsonStrSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, it := range arr {
		if s := jsonStr(it); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func extractRawText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var arr []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &arr) == nil {
		var parts []string
		for _, it := range arr {
			if it.Text != "" {
				parts = append(parts, it.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return string(raw)
}

func clipTaskText(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if len(s) <= chatTaskCmdLimit {
		return s
	}
	r := []rune(s)
	if len(r) > chatTaskCmdLimit {
		return string(r[:chatTaskCmdLimit]) + "…"
	}
	return s
}
