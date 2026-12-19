package history

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TraceEvent 是会话里某个区间（如讨论的一轮执行）内的一次工具/命令/技能/网页调用。
type TraceEvent struct {
	At     time.Time `json:"at,omitzero"`
	Kind   string    `json:"kind"` // tool | cli | mcp | skill | web | search
	Name   string    `json:"name"`
	Detail string    `json:"detail,omitempty"`
	Count  int       `json:"count,omitempty"`
	Failed bool      `json:"failed,omitempty"`
}

// TraceFile 是本轮执行中通过写入/编辑工具可靠改动过的文件记录。
type TraceFile struct {
	Path string `json:"path"`
	Op   string `json:"op,omitempty"` // write | edit | delete
}

// TraceTest 是本轮执行中真实运行过的测试命令及其结果（不推演、不伪造通过）。
type TraceTest struct {
	Command string `json:"command"`
	Status  string `json:"status"` // passed | failed | unknown
}

// TraceSummary 是一轮执行的过程汇总与精简时间线（最多保留最近 maxTraceEvents 条）。
type TraceSummary struct {
	Tools    int          `json:"tools,omitempty"`
	Commands int          `json:"commands,omitempty"`
	Skills   int          `json:"skills,omitempty"`
	MCP      int          `json:"mcp,omitempty"`
	Web      int          `json:"web,omitempty"`
	Failed   int          `json:"failed,omitempty"`
	Events   []TraceEvent `json:"events,omitempty"`
	Files    []TraceFile  `json:"files,omitempty"`
	Tests    []TraceTest  `json:"tests,omitempty"`
}

const (
	maxTraceEvents = 50
	maxTraceDetail = 100
	maxTraceFiles  = 40
	maxTraceTests  = 12
)

// ScanTrace 扫描会话文件 [startOffset, endOffset) 范围内的工具/命令/技能/网页调用。
// endOffset <= 0 表示读到当前文件末尾。返回汇总、原始调用总次数、本次读到的字节位置。
func ScanTrace(agent, sessionID, reported string, startOffset, endOffset int64) (TraceSummary, int, int64, error) {
	path := TranscriptPath(agent, sessionID, reported)
	if path == "" {
		return TraceSummary{}, 0, startOffset, nil
	}
	agent = transcriptFormat(agent, path)
	var msgs []ChatMessage
	var next int64
	if db, id, ok := OpenCodeSource(path); ok {
		var err error
		msgs, next, err = readOpenCodeChatNew(db, id, max(0, startOffset))
		if err != nil {
			return TraceSummary{}, 0, startOffset, err
		}
	} else if agent == "grok" {
		var err error
		msgs, next, err = readGrokNew(path, max(0, startOffset))
		if err != nil {
			return TraceSummary{}, 0, startOffset, err
		}
	} else {
		src, size, err := openScanFile(path, os.Open)
		if err != nil {
			return TraceSummary{}, 0, startOffset, err
		}
		defer src.Close()
		if startOffset < 0 || startOffset > size {
			startOffset = 0
		}
		limit := size
		if endOffset > 0 && endOffset < limit {
			limit = endOffset
		}
		if limit <= startOffset {
			return TraceSummary{}, 0, startOffset, nil
		}
		paged := agent == "codex" && codexPaginated(src)
		if _, err := src.Seek(startOffset, io.SeekStart); err != nil {
			return TraceSummary{}, 0, startOffset, err
		}
		buf := make([]byte, limit-startOffset)
		n, err := io.ReadFull(src, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return TraceSummary{}, 0, startOffset, err
		}
		buf = buf[:n]
		if idx := bytes.LastIndexByte(buf, '\n'); idx >= 0 {
			buf = buf[:idx+1]
		} else {
			return TraceSummary{}, 0, startOffset, nil
		}
		next = startOffset + int64(len(buf))
		full := &antigravityFull{path: path}
		off := startOffset
		for len(buf) > 0 {
			var line []byte
			if i := bytes.IndexByte(buf, '\n'); i >= 0 {
				line, buf = buf[:i], buf[i+1:]
			} else {
				line, buf = buf, nil
			}
			lineLen := int64(len(line) + 1)
			raw := bytes.TrimSpace(line)
			if len(raw) > 0 {
				if agent == "antigravity" {
					raw = full.line(raw)
				}
				if m := decodeChatLine(agent, raw, off, paged); m != nil {
					msgs = append(msgs, *m)
				}
			}
			off += lineLen
		}
	}
	return buildTraceSummary(agent, msgs), countTraceCalls(msgs), next, nil
}

func countTraceCalls(msgs []ChatMessage) int {
	n := 0
	for _, m := range msgs {
		for _, b := range m.Blocks {
			if b.Type == "tool-call" && b.Name != "" {
				n++
			}
		}
	}
	return n
}

func agentEmitsToolResults(agent string) bool {
	return agent == "claude" || agent == "codex" || agent == "grok" || agent == "opencode"
}

func buildTraceSummary(agent string, msgs []ChatMessage) TraceSummary {
	var sum TraceSummary
	failed := map[string]bool{}
	seenResult := map[string]bool{}
	confirmedPass := map[string]bool{}
	// 仅 Claude 的 tool_result 原生自带可靠 is_error 语义；Codex 需明确解析到 exit_code=0 才确认通过，Grok 不伪造通过。
	reliablePass := agent == "claude"
	for _, m := range msgs {
		for _, b := range m.Blocks {
			if b.Type == "tool-result" && b.CallID != "" {
				seenResult[b.CallID] = true
				if b.IsError {
					failed[b.CallID] = true
				} else if reliablePass || (b.exitCode != nil && *b.exitCode == 0) {
					confirmedPass[b.CallID] = true
				}
			}
		}
	}
	var events []TraceEvent
	var files []TraceFile
	fileIdx := map[string]int{}
	var tests []TraceTest
	for _, m := range msgs {
		var at time.Time
		if m.Timestamp != nil && *m.Timestamp > 0 {
			at = time.UnixMilli(*m.Timestamp)
		}
		for _, b := range m.Blocks {
			if b.Type != "tool-call" || b.Name == "" {
				continue
			}
			isFailed := b.CallID != "" && failed[b.CallID]
			ev := classifyTraceTool(b.Name, b.Input, at, isFailed)
			if isFailed {
				sum.Failed++
			}
			switch ev.Kind {
			case "cli":
				sum.Commands++
				if cmd := extractTraceCommand(b.Input); isTestRunnerCommand(cmd) && len(tests) < maxTraceTests {
					status := "unknown"
					if isFailed {
						status = "failed"
					} else if b.CallID != "" && confirmedPass[b.CallID] {
						status = "passed"
					}
					tests = append(tests, TraceTest{Command: oneLineTrace(cmd, maxTraceDetail), Status: status})
				}
			case "skill":
				sum.Skills++
			case "mcp":
				sum.MCP++
			case "web", "search":
				sum.Web++
			default:
				sum.Tools++
			}
			fileConfirmed := !isFailed
			if b.CallID != "" && agentEmitsToolResults(agent) {
				// 会话产出 tool-result 时，必须看到该写/改调用的成功回执才归属为已改动文件，避免把未确认/被拒调用误报为交付物。
				fileConfirmed = seenResult[b.CallID] && !isFailed
			}
			if fileConfirmed {
				for _, tf := range extractTraceFiles(b.Name, b.Input) {
					if idx, ok := fileIdx[tf.Path]; ok {
						files[idx].Op = tf.Op
					} else if len(files) < maxTraceFiles {
						fileIdx[tf.Path] = len(files)
						files = append(files, tf)
					}
				}
			}
			if n := len(events); n > 0 && events[n-1].Kind == ev.Kind && events[n-1].Name == ev.Name && events[n-1].Detail == ev.Detail && events[n-1].Failed == ev.Failed {
				if events[n-1].Count == 0 {
					events[n-1].Count = 2
				} else {
					events[n-1].Count++
				}
				continue
			}
			events = append(events, ev)
		}
	}
	if len(events) > maxTraceEvents {
		events = events[len(events)-maxTraceEvents:]
	}
	sum.Events = events
	sum.Files = files
	sum.Tests = tests
	return sum
}

func classifyTraceTool(name string, input json.RawMessage, at time.Time, failed bool) TraceEvent {
	ev := TraceEvent{At: at, Kind: "tool", Name: name, Failed: failed}
	var fields map[string]any
	if len(input) > 0 {
		json.Unmarshal(input, &fields)
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := fields[k].(string); ok && strings.TrimSpace(v) != "" {
				return oneLineTrace(v, maxTraceDetail)
			}
		}
		return ""
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(name, "mcp__"):
		parts := strings.SplitN(strings.TrimPrefix(name, "mcp__"), "__", 2)
		ev.Kind = "mcp"
		if len(parts) == 2 {
			ev.Name = parts[0] + " · " + parts[1]
		}
		ev.Detail = str("query", "path", "url", "command", "name", "id")
	case lower == "call_mcp_tool" || lower == "calldynamictool":
		ev.Kind = "mcp"
		srv := str("ServerName", "server", "namespace")
		tool := str("ToolName", "tool", "toolName")
		if srv != "" && tool != "" {
			ev.Name = srv + " · " + tool
		} else if tool != "" {
			ev.Name = tool
		}
	case lower == "skill":
		ev.Kind = "skill"
		ev.Name = str("skill", "name")
		if ev.Name == "" {
			ev.Name = name
		}
		ev.Detail = str("args")
	case lower == "bash" || lower == "shell" || lower == "exec_command" || lower == "run_terminal_command" || lower == "run_command" || lower == "commandexecution":
		ev.Kind = "cli"
		ev.Name = "shell"
		ev.Detail = str("command", "CommandLine", "cmd", "script")
	case lower == "websearch" || lower == "search_web" || lower == "web_search_call" || lower == "web.search":
		ev.Kind = "search"
		ev.Name = "search"
		ev.Detail = str("query", "q")
	case lower == "webfetch" || lower == "fetch_url" || lower == "read_url_content":
		ev.Kind = "web"
		ev.Name = "web"
		ev.Detail = str("url", "Url")
	default:
		detail := str("file_path", "path", "Path", "TargetFile", "pattern", "query", "Query", "command", "url", "description")
		if (lower == "read" || lower == "read_file") && strings.HasSuffix(detail, "/SKILL.md") {
			ev.Kind = "skill"
			ev.Name = filepath.Base(filepath.Dir(detail))
		} else {
			ev.Detail = shortTracePath(detail)
		}
	}
	return ev
}

func oneLineTrace(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func shortTracePath(s string) string {
	if !strings.HasPrefix(s, "/") {
		return s
	}
	// 只留最后两级目录和文件名，避免把本机完整目录树铺在卡片里
	parts := strings.Split(filepath.Clean(s), string(filepath.Separator))
	if len(parts) > 3 {
		return filepath.Join(parts[len(parts)-3:]...)
	}
	return s
}

func extractTraceCommand(input json.RawMessage) string {
	if len(input) == 0 {
		return ""
	}
	var fields map[string]any
	if json.Unmarshal(input, &fields) != nil {
		return ""
	}
	for _, k := range []string{"command", "CommandLine", "cmd", "script"} {
		switch v := fields[k].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		case []any:
			var parts []string
			for _, item := range v {
				if s, ok := item.(string); ok && s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) == 0 {
				continue
			}
			if len(parts) == 3 && isShellExecutable(parts[0]) && (parts[1] == "-c" || parts[1] == "-lc") {
				return strings.TrimSpace(parts[2])
			}
			return strings.TrimSpace(strings.Join(parts, " "))
		}
	}
	return ""
}

// isTestRunnerCommand 仅识别明确位于命令可执行位置的测试套件调用，
// 通过按 shell 分隔符拆分、跳过引号内参数及前置环境变量/env/time 包装，避免 git commit -m "fix go test" 误判。
func isTestRunnerCommand(cmd string) bool {
	return isTestRunnerCommandDepth(cmd, 0)
}

func isTestRunnerCommandDepth(cmd string, depth int) bool {
	if strings.TrimSpace(cmd) == "" || depth > 2 {
		return false
	}
	for _, seg := range splitShellCommandSegments(cmd) {
		if isTestRunnerSegment(seg, depth) {
			return true
		}
	}
	return false
}

func splitShellCommandSegments(cmd string) [][]string {
	var segs [][]string
	var cur []string
	var tok strings.Builder
	hasTok := false
	flushTok := func() {
		if hasTok {
			cur = append(cur, tok.String())
			tok.Reset()
			hasTok = false
		}
	}
	flushSeg := func() {
		flushTok()
		if len(cur) > 0 {
			segs = append(segs, cur)
			cur = nil
		}
	}

	inSingle, inDouble := false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				tok.WriteByte(c)
				hasTok = true
			}
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(cmd) {
				next := cmd[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					tok.WriteByte(next)
					hasTok = true
					i++
					continue
				}
			}
			if c == '"' {
				inDouble = false
			} else {
				tok.WriteByte(c)
				hasTok = true
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
			hasTok = true
		case '"':
			inDouble = true
			hasTok = true
		case '\\':
			if i+1 < len(cmd) {
				i++
				if cmd[i] != '\n' {
					tok.WriteByte(cmd[i])
					hasTok = true
				}
			}
		case ' ', '\t', '\r':
			flushTok()
		case '\n', ';', '(', ')':
			flushSeg()
		case '&', '|':
			flushSeg()
			if i+1 < len(cmd) && cmd[i+1] == c {
				i++
			}
		default:
			tok.WriteByte(c)
			hasTok = true
		}
	}
	flushSeg()
	return segs
}

func isShellEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		if i == 0 && c >= '0' && c <= '9' {
			return false
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func isShellExecutable(tok string) bool {
	base := strings.ToLower(filepath.Base(tok))
	return base == "sh" || base == "bash" || base == "zsh" || base == "dash"
}

func isTestRunnerSegment(tokens []string, depth int) bool {
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if isShellEnvAssignment(tok) {
			i++
			continue
		}
		base := strings.ToLower(filepath.Base(tok))
		switch base {
		case "env":
			i++
			for i < len(tokens) {
				t := tokens[i]
				if t == "--" {
					i++
					break
				}
				if t == "-u" || t == "-C" || t == "-P" || t == "--unset" || t == "--chdir" {
					i += 2
					continue
				}
				if strings.HasPrefix(t, "-") || isShellEnvAssignment(t) {
					i++
					continue
				}
				break
			}
			continue
		case "time", "nohup", "fvm", "npx":
			i++
			for i < len(tokens) && strings.HasPrefix(tokens[i], "-") {
				i++
			}
			continue
		case "command":
			i++
			for i < len(tokens) && strings.HasPrefix(tokens[i], "-") {
				if tokens[i] == "-v" || tokens[i] == "-V" {
					return false
				}
				i++
			}
			continue
		case "uv", "poetry":
			if i+1 < len(tokens) && strings.ToLower(tokens[i+1]) == "run" {
				i += 2
				for i < len(tokens) && strings.HasPrefix(tokens[i], "-") {
					i++
				}
				continue
			}
		case "bundle":
			if i+1 < len(tokens) && strings.ToLower(tokens[i+1]) == "exec" {
				i += 2
				continue
			}
		}
		break
	}
	if i >= len(tokens) {
		return false
	}
	execName := strings.ToLower(filepath.Base(tokens[i]))
	args := tokens[i+1:]

	if isShellExecutable(execName) {
		for j := 0; j < len(args)-1; j++ {
			if args[j] == "-c" || args[j] == "-lc" {
				return isTestRunnerCommandDepth(args[j+1], depth+1)
			}
		}
		return false
	}

	nextNonFlag := func(list []string) (string, int) {
		for idx, a := range list {
			if a == "--" {
				return "", -1
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			return strings.ToLower(a), idx
		}
		return "", -1
	}

	switch execName {
	case "pytest", "jest", "vitest", "rspec", "phpunit", "ctest":
		return true
	case "go", "cargo", "flutter", "mvn", "gradle", "gradlew", "dotnet", "swift":
		sub, _ := nextNonFlag(args)
		return sub == "test"
	case "npm", "pnpm", "yarn", "bun":
		sub, idx := nextNonFlag(args)
		if sub == "test" || (execName == "npm" && sub == "t") {
			return true
		}
		if sub == "run" && idx >= 0 {
			script, _ := nextNonFlag(args[idx+1:])
			return script == "test"
		}
		if sub == "exec" && idx >= 0 {
			return isTestRunnerSegment(args[idx+1:], depth+1)
		}
		return false
	case "python", "python3":
		for j := 0; j < len(args)-1; j++ {
			if args[j] == "-m" {
				mod := strings.ToLower(args[j+1])
				return mod == "unittest" || mod == "pytest"
			}
		}
		return false
	case "xcodebuild":
		for _, a := range args {
			if strings.ToLower(a) == "test" {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// extractTraceFiles 从明确写/改/删文件的工具入参中提取路径；只采信确定变更类工具，不臆测只读工具或任意 shell。
func extractTraceFiles(name string, input json.RawMessage) []TraceFile {
	if len(input) == 0 {
		return nil
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	op := ""
	switch lower {
	case "write", "write_file", "write_to_file", "create_file":
		op = "write"
	case "edit", "edit_file", "multiedit", "multi_edit", "replace_file_content", "multi_replace_file_content", "notebookedit":
		op = "edit"
	case "apply_patch":
		return extractApplyPatchFiles(input)
	default:
		return nil
	}
	var fields map[string]any
	if json.Unmarshal(input, &fields) != nil {
		return nil
	}
	for _, k := range []string{"file_path", "path", "Path", "TargetFile", "notebook_path"} {
		if v, ok := fields[k].(string); ok {
			p := strings.TrimSpace(v)
			if p != "" {
				return []TraceFile{{Path: p, Op: op}}
			}
		}
	}
	return nil
}

func extractApplyPatchFiles(input json.RawMessage) []TraceFile {
	var raw string
	if json.Unmarshal(input, &raw) != nil {
		var fields map[string]any
		if json.Unmarshal(input, &fields) == nil {
			for _, k := range []string{"patch", "input", "content"} {
				if v, ok := fields[k].(string); ok && v != "" {
					raw = v
					break
				}
			}
		}
	}
	if raw == "" {
		return nil
	}
	var out []TraceFile
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "*** Add File: "):
			if p := strings.TrimSpace(strings.TrimPrefix(line, "*** Add File: ")); p != "" {
				out = append(out, TraceFile{Path: p, Op: "write"})
			}
		case strings.HasPrefix(line, "*** Update File: "):
			if p := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: ")); p != "" {
				out = append(out, TraceFile{Path: p, Op: "edit"})
			}
		case strings.HasPrefix(line, "*** Delete File: "):
			if p := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File: ")); p != "" {
				out = append(out, TraceFile{Path: p, Op: "delete"})
			}
		}
	}
	return out
}
