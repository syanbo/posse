package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/rpc"
)

func TestPermissionDecision(t *testing.T) {
	allow := permissionDecision("allow")
	var doc map[string]any
	if err := json.Unmarshal([]byte(allow), &doc); err != nil {
		t.Fatal(err)
	}
	out := doc["hookSpecificOutput"].(map[string]any)
	if out["hookEventName"] != "PermissionRequest" {
		t.Fatalf("event %v", out["hookEventName"])
	}
	if out["decision"].(map[string]any)["behavior"] != "allow" {
		t.Fatalf("decision %v", out["decision"])
	}
	if permissionDecision("deny") == "" || permissionDecision("") != "" || permissionDecision("ask") != "" {
		t.Fatal("only allow and deny are written")
	}
}

// hook 参数不足也不能让 agent 看到失败：退出码 0，需要 JSON 的 agent 照样拿到 {}。
func TestHookMissingArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"claude"}, {"cursor"}, {"antigravity"}, {"grok"}} {
		var out, errOut bytes.Buffer
		e := &env{out: &out, errOut: &errOut}
		if err := cmdHook(e, args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		want := ""
		if len(args) == 1 && (args[0] == "cursor" || args[0] == "antigravity" || args[0] == "grok") {
			want = "{}\n"
		}
		if out.String() != want {
			t.Fatalf("%v: stdout %q, want %q", args, out.String(), want)
		}
	}
}

// 子 agent 交来的大事件（工具输出超过 1 MB）不能丢掉 agent_id，不然常驻进程把它记成主 agent 在工作。
func TestHookLargePayloadKeepsAttribution(t *testing.T) {
	dir, err := os.MkdirTemp("", "hk")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan hookParams, 1)
	srv := rpc.NewServer()
	srv.Handle("hook.event", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p hookParams
		json.Unmarshal(raw, &p)
		got <- p
		return map[string]any{}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	big, _ := json.Marshal(map[string]any{"session_id": "s1", "agent_id": "sub1", "hook_event_name": "PostToolUse",
		"tool_name": "Read", "tool_response": strings.Repeat("x", 2<<20)})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go func() { w.Write(big); w.Close() }()
	defer func(f *os.File) { os.Stdin = f }(os.Stdin)
	os.Stdin = r
	t.Setenv("POSSE_TERMINAL_ID", "t_1")
	t.Setenv("POSSE_SOCKET", sock)
	var out, errOut bytes.Buffer
	if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{"claude", "PostToolUse"}); err != nil {
		t.Fatal(err)
	}
	p := <-got
	if len(p.Payload) == 0 || len(p.Payload) > maxHookPayload {
		t.Fatalf("payload %d bytes; stderr %s", len(p.Payload), errOut.String())
	}
	if _, ok := agent.MapEvent("claude", "PostToolUse", p.Payload); ok {
		t.Fatalf("subagent event counted for the main agent: %.200s", p.Payload)
	}
	if agent.SessionOf(p.Payload) != "s1" {
		t.Fatalf("session lost: %.200s", p.Payload)
	}
}

type hookParams struct {
	Payload json.RawMessage `json:"payload"`
}

func TestHookWritesSessionBrief(t *testing.T) {
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	srv.Handle("hook.event", func(_ context.Context, raw json.RawMessage) (any, error) {
		return map[string]any{"brief": "Recent sessions"}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	w.Close()
	defer func(f *os.File) { os.Stdin = f }(os.Stdin)
	os.Stdin = r
	t.Setenv("POSSE_TERMINAL_ID", "t_1")
	t.Setenv("POSSE_SOCKET", sock)
	for _, name := range []string{"claude", "antigravity"} {
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{name, "SessionStart"}); err != nil {
			t.Fatal(err)
		}
		want := agent.DeliveryOutput(name, "SessionStart", "Recent sessions") + "\n"
		if out.String() != want {
			t.Fatalf("%s stdout %s", name, out.String())
		}
	}
}

func TestHookDeliverBeatsBrief(t *testing.T) {
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	srv.Handle("hook.event", func(_ context.Context, raw json.RawMessage) (any, error) {
		return map[string]any{"deliver": "nudge", "brief": "Recent sessions"}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	w.Close()
	defer func(f *os.File) { os.Stdin = f }(os.Stdin)
	os.Stdin = r
	t.Setenv("POSSE_TERMINAL_ID", "t_1")
	t.Setenv("POSSE_SOCKET", sock)
	var out, errOut bytes.Buffer
	if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{"claude", "PostToolUse"}); err != nil {
		t.Fatal(err)
	}
	want := agent.DeliveryOutput("claude", "PostToolUse", "nudge") + "\n"
	if out.String() != want {
		t.Fatalf("stdout %s", out.String())
	}
}

func TestHookAntigravityStopStdout(t *testing.T) {
	deliver := "Posse: k_1 finished. Run `posse task inbox` to read."
	cases := []struct {
		name     string
		termID   string
		reply    map[string]any
		closed   bool
		wantLine string
	}{
		{
			name:     "deliver returns single continue json",
			termID:   "t_1",
			reply:    map[string]any{"deliver": deliver},
			wantLine: `{"decision":"continue","reason":` + mustJSONString(t, deliver) + `}`,
		},
		{
			name:     "empty reply returns single empty json",
			termID:   "t_1",
			reply:    map[string]any{},
			wantLine: `{}`,
		},
		{
			name:     "rpc unavailable returns single empty json",
			termID:   "t_1",
			closed:   true,
			wantLine: `{}`,
		},
		{
			name:     "missing terminal id returns single empty json",
			termID:   "",
			wantLine: `{}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "hk")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			sock := filepath.Join(dir, "s.sock")
			if !tc.closed {
				ln, err := net.Listen("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				srv := rpc.NewServer()
				srv.Handle("hook.event", func(_ context.Context, raw json.RawMessage) (any, error) {
					return tc.reply, nil
				})
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go srv.Serve(ctx, ln)
			}
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			w.Close()
			defer func(f *os.File) { os.Stdin = f }(os.Stdin)
			os.Stdin = r
			t.Setenv("POSSE_TERMINAL_ID", tc.termID)
			t.Setenv("POSSE_SOCKET", sock)
			var out, errOut bytes.Buffer
			if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{"antigravity", "Stop"}); err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.wantLine+"\n" {
				t.Fatalf("stdout = %q, want %q", out.String(), tc.wantLine+"\n")
			}
			var doc map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &doc); err != nil {
				t.Fatalf("invalid json: %v (%q)", err, out.String())
			}
		})
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// 极大的截断 JSON 或不是对象的 JSON：解析时只读到 maxHookInput 为止，剩下的读掉不留，不带 payload。
func TestHookInputHardCap(t *testing.T) {
	defer func(n int) { maxHookInput = n }(maxHookInput)
	maxHookInput = 4 << 20
	for _, prefix := range []string{`{"session_id":"s1","tool_response":"`, `[`} {
		var unit string
		if prefix == "[" {
			unit = "1,"
		} else {
			unit = "x"
		}
		r := &capReader{prefix: prefix, unit: unit, n: 10 * maxHookInput}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got := readHookInput(r, maxHookPayload)
		runtime.ReadMemStats(&after)
		if got != nil {
			t.Fatalf("%s: payload %d bytes", prefix, len(got))
		}
		if r.left() != 0 {
			t.Fatalf("%s: %d bytes left unread", prefix, r.left())
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > uint64(6*maxHookInput) {
			t.Fatalf("%s: allocated %d MB for a %d MB input", prefix, alloc>>20, r.n>>20)
		}
	}
}

// capReader 给出 prefix 后重复 unit，共 n 字节，不在内存里攒着。
type capReader struct {
	prefix, unit string
	n, off       int
}

func (r *capReader) left() int { return r.n - r.off }

func (r *capReader) Read(p []byte) (int, error) {
	if r.off >= r.n {
		return 0, io.EOF
	}
	k := 0
	for k < len(p) && r.off < r.n {
		if r.off < len(r.prefix) {
			p[k] = r.prefix[r.off]
		} else {
			p[k] = r.unit[(r.off-len(r.prefix))%len(r.unit)]
		}
		k++
		r.off++
	}
	return k, nil
}

// TestHookReadOnlyGuards 验证只读角色在三家硬隔离引擎上的 PreToolUse / PermissionRequest 拦截边界：
// 1. Claude PreToolUse (POSSE_READONLY=1)：放行 Read / 安全 Write($POSSE_NOTES/discussions/) / 只读 Bash，拒绝 Edit / 越界 Write / 危险 Bash / MCP；
// 2. Codex PermissionRequest (POSSE_READONLY=1)：直接硬拒绝；
// 3. Antigravity PreToolUse (POSSE_READONLY=1)：显式白名单放行只读工具，拒绝 invoke_subagent / run_workflow / swarm / Eager MCP。
func TestHookReadOnlyGuards(t *testing.T) {
	notesDir := filepath.Join(t.TempDir(), ".posse")
	discDraft := filepath.Join(notesDir, "discussions", "m1", "reply.md")
	outsideFile := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.MkdirAll(filepath.Dir(discDraft), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POSSE_TERMINAL_ID", "t_ro")
	t.Setenv("POSSE_READONLY", "1")
	t.Setenv("POSSE_NOTES", notesDir)
	t.Setenv("POSSE_SOCKET", "")

	runHook := func(agentName, event, stdinJSON string) string {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = w.WriteString(stdinJSON)
			_ = w.Close()
		}()
		orig := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = orig
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{agentName, event}); err != nil {
			t.Fatalf("%s %s: %v", agentName, event, err)
		}
		return strings.TrimSpace(out.String())
	}

	// 1. Claude PreToolUse
	if got := runHook("claude", "PreToolUse", `{"tool_name":"Read","tool_input":{"file_path":"/etc/hosts"}}`); !strings.Contains(got, `"permissionDecision":"allow"`) {
		t.Fatalf("claude Read should allow, got %q", got)
	}
	writeDraft, _ := json.Marshal(map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": discDraft}})
	if got := runHook("claude", "PreToolUse", string(writeDraft)); !strings.Contains(got, `"permissionDecision":"allow"`) {
		t.Fatalf("claude Write to discussions notes should allow, got %q", got)
	}
	writeOutside, _ := json.Marshal(map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": outsideFile}})
	if got := runHook("claude", "PreToolUse", string(writeOutside)); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude Write outside discussions notes should deny, got %q", got)
	}
	if got := runHook("claude", "PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"rm -rf ."}}`); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude dangerous Bash should deny, got %q", got)
	}
	if got := runHook("claude", "PreToolUse", `{"tool_name":"mcp__github__create_issue","tool_input":{}}`); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude MCP tool should deny, got %q", got)
	}

	// 2. Codex PermissionRequest
	if got := runHook("codex", "PermissionRequest", `{"tool_name":"Bash","tool_input":{"command":"touch x"}}`); !strings.Contains(got, `"behavior":"deny"`) {
		t.Fatalf("codex PermissionRequest in readonly must deny, got %q", got)
	}

	// 3. Antigravity PreToolUse 全工具白名单
	for _, safe := range []string{
		`{"toolCall":{"name":"read_file","args":{"Path":"/tmp/a"}}}`,
		`{"toolCall":{"name":"grep_search","args":{}}}`,
		`{"toolCall":{"name":"list_dir","args":{}}}`,
	} {
		if got := runHook("antigravity", "PreToolUse", safe); !strings.Contains(got, `"decision":"allow"`) {
			t.Fatalf("antigravity safe tool %s should allow, got %q", safe, got)
		}
	}
	for _, blocked := range []string{
		`{"toolCall":{"name":"invoke_subagent","args":{"TypeName":"self"}}}`,
		`{"toolCall":{"name":"run_workflow","args":{}}}`,
		`{"toolCall":{"name":"swarm","args":{}}}`,
		`{"toolCall":{"name":"mcp_custom_eager_write","args":{}}}`,
		`{"toolCall":{"name":"edit_file","args":{}}}`,
	} {
		if got := runHook("antigravity", "PreToolUse", blocked); !strings.Contains(got, `"decision":"deny"`) {
			t.Fatalf("antigravity side-effect tool %s must deny, got %q", blocked, got)
		}
	}

	// 4. 只读任务报告目录 $POSSE_NOTES/tasks/<POSSE_TASK_ID>/ 与定时任务 memory-write 放行
	t.Setenv("POSSE_TASK_ID", "k_ro1")
	t.Setenv("POSSE_SCHEDULE_ID", "sc_ro1")
	taskRep := filepath.Join(notesDir, "tasks", "k_ro1", "report.md")
	writeTaskRep, _ := json.Marshal(map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": taskRep}})
	if got := runHook("claude", "PreToolUse", string(writeTaskRep)); !strings.Contains(got, `"permissionDecision":"allow"`) {
		t.Fatalf("claude readonly Write to own task notes should allow, got %q", got)
	}
	otherRep := filepath.Join(notesDir, "tasks", "k_other", "report.md")
	writeOtherRep, _ := json.Marshal(map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": otherRep}})
	if got := runHook("claude", "PreToolUse", string(writeOtherRep)); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude readonly Write to other task notes must deny, got %q", got)
	}
	if got := runHook("claude", "PreToolUse", `{"tool_name":"Bash","tool_input":{"command":"posse schedule memory-write --body ok"}}`); !strings.Contains(got, `"permissionDecision":"allow"`) {
		t.Fatalf("claude readonly schedule memory-write should allow, got %q", got)
	}
}

// TestHookWritePathsEnforcementAndLiveReload 验证 Phase 2.1 WritePaths 硬拦截核心契约：
// 1. Claude 非只读（ask/skip）命中 WritePaths 时 stdout 必须为空（绝不输出 allow，避免绕过 ask 审批）；越界时硬输出 deny；
// 2. Antigravity 非只读命中 WritePaths 输出 allow，越界或软链逃逸输出 deny；
// 3. 动态更新 role-policies.json 后，已存活终端下一次工具调用立即生效；
// 4. 策略文件损坏且无可用 socket 时 fail-closed 拒绝写操作。
func TestHookWritePathsEnforcementAndLiveReload(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	outside := t.TempDir()
	notes := filepath.Join(t.TempDir(), ".posse")
	if err := os.MkdirAll(filepath.Join(ws, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "internal"), 0o700); err != nil {
		t.Fatal(err)
	}
	linkEscape := filepath.Join(ws, "docs", "link_out")
	if err := os.Symlink(outside, linkEscape); err != nil {
		t.Fatal(err)
	}
	if err := agent.SaveBotPolicies(home, map[string]agent.BotPolicyEntry{
		"role_docs": {
			Permission: "ask",
			WritePaths: []string{"docs/**"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("POSSE_HOME", home)
	t.Setenv("POSSE_TERMINAL_ID", "t_wp")
	t.Setenv("POSSE_BOT_ID", "role_docs")
	t.Setenv("POSSE_WORKSPACE_PATH", ws)
	t.Setenv("POSSE_NOTES", notes)
	t.Setenv("POSSE_TASK_ID", "k_wp1")
	t.Setenv("POSSE_READONLY", "")
	t.Setenv("POSSE_LARK_APPROVAL", "")
	t.Setenv("POSSE_SOCKET", filepath.Join(home, "missing.sock"))

	runHook := func(agentName, event string, payload any) string {
		raw, _ := json.Marshal(payload)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = w.Write(raw)
			_ = w.Close()
		}()
		orig := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = orig
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{agentName, event}); err != nil {
			t.Fatalf("%s %s: %v", agentName, event, err)
		}
		return strings.TrimSpace(out.String())
	}

	// Claude 命中 WritePaths：必须无 stdout（不输出 permissionDecision: allow，保留 ask 审批链）
	if got := runHook("claude", "PreToolUse", map[string]any{
		"tool_name":  "Write",
		"tool_input": map[string]any{"file_path": filepath.Join(ws, "docs", "a.md")},
		"cwd":        ws,
	}); got != "" {
		t.Fatalf("claude allowed write must NOT emit allow decision, got %q", got)
	}
	// Claude 越界写：必须输出 deny
	if got := runHook("claude", "PreToolUse", map[string]any{
		"tool_name":  "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(ws, "internal", "x.go")},
		"cwd":        ws,
	}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude out-of-scope Edit must deny, got %q", got)
	}
	// Claude 软链逃逸：必须输出 deny
	if got := runHook("claude", "PreToolUse", map[string]any{
		"tool_name":  "Write",
		"tool_input": map[string]any{"file_path": filepath.Join(linkEscape, "pwn.txt")},
		"cwd":        ws,
	}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude symlink escape must deny, got %q", got)
	}

	// Antigravity 命中 WritePaths 输出 allow，越界输出 deny
	if got := runHook("antigravity", "PreToolUse", map[string]any{
		"cwd": ws,
		"toolCall": map[string]any{
			"name": "write_to_file",
			"args": map[string]any{"TargetFile": filepath.Join(ws, "docs", "b.md")},
		},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("antigravity allowed write should allow, got %q", got)
	}
	if got := runHook("antigravity", "PreToolUse", map[string]any{
		"cwd": ws,
		"toolCall": map[string]any{
			"name": "replace_file_content",
			"args": map[string]any{"TargetFile": filepath.Join(ws, "internal", "x.go")},
		},
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("antigravity out-of-scope write must deny, got %q", got)
	}

	// 动态修改 role-policies.json 放开 internal/** 后，同一存活终端立即放行
	if err := agent.SaveBotPolicies(home, map[string]agent.BotPolicyEntry{
		"role_docs": {
			Permission: "skip",
			WritePaths: []string{"docs/**", "internal/**"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if got := runHook("antigravity", "PreToolUse", map[string]any{
		"cwd": ws,
		"toolCall": map[string]any{
			"name": "replace_file_content",
			"args": map[string]any{"TargetFile": filepath.Join(ws, "internal", "x.go")},
		},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("live policy reload should allow updated writePath, got %q", got)
	}

	// 策略文件损坏且无可用 socket 时 fail-closed 拒绝
	if err := os.WriteFile(agent.BotPoliciesPath(home), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runHook("claude", "PreToolUse", map[string]any{
		"tool_name":  "Write",
		"tool_input": map[string]any{"file_path": filepath.Join(ws, "docs", "a.md")},
		"cwd":        ws,
	}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("corrupt policy file with unreachable socket must fail-closed deny, got %q", got)
	}
}

// TestHookExternalApprovalEnv 验证本地群聊外部审批环境变量（POSSE_EXTERNAL_APPROVAL=1，无 POSSE_LARK_APPROVAL）
// 真实触发 Antigravity PreToolUse 与 Claude PermissionRequest 的 hook.permission.hold，并在异常/空响应时按 fail-closed 拒绝。
func TestHookExternalApprovalEnv(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hkext")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var holdCount int
	nextBehavior := "allow"
	nextErr := error(nil)
	srv := rpc.NewServer()
	srv.Handle("hook.permission.hold", func(ctx context.Context, raw json.RawMessage) (any, error) {
		holdCount++
		if nextErr != nil {
			return nil, nextErr
		}
		return map[string]any{"behavior": nextBehavior}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	t.Setenv("POSSE_SOCKET", sock)
	t.Setenv("POSSE_TERMINAL_ID", "t_disc_ext")
	t.Setenv("POSSE_LARK_APPROVAL", "")
	t.Setenv("POSSE_EXTERNAL_APPROVAL", "1")
	t.Setenv("POSSE_READONLY", "")
	t.Setenv("POSSE_BOT_ID", "")

	runHook := func(agentName, event string, payload any) string {
		t.Helper()
		raw, _ := json.Marshal(payload)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = w.Write(raw)
			_ = w.Close()
		}()
		orig := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = orig
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{agentName, event}); err != nil {
			t.Fatalf("cmdHook(%s, %s): %v", agentName, event, err)
		}
		return strings.TrimSpace(out.String())
	}

	// 1. Antigravity PreToolUse 非只读命令必须走 hook.permission.hold（绝不静默 allow）
	nextBehavior = "deny"
	got := runHook("antigravity", "PreToolUse", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "git push origin main"}},
	})
	if holdCount != 1 || !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("agy external approval deny failed: holdCount=%d out=%q", holdCount, got)
	}
	nextBehavior = "allow"
	got = runHook("antigravity", "PreToolUse", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "git push origin main"}},
	})
	if holdCount != 2 || !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("agy external approval allow failed: holdCount=%d out=%q", holdCount, got)
	}

	// 2. Claude PermissionRequest 走 hook.permission.hold；RPC 失败时在外部审批模式下 fail-closed 返回 deny
	nextBehavior = "allow"
	got = runHook("claude", "PermissionRequest", map[string]any{
		"tool_name": "Bash", "tool_input": map[string]any{"command": "git push origin main"},
	})
	if holdCount != 3 || !strings.Contains(got, `"behavior":"allow"`) {
		t.Fatalf("claude external approval allow failed: holdCount=%d out=%q", holdCount, got)
	}
	nextErr = rpc.Errorf(rpc.CodeTimeout, "timed out")
	got = runHook("claude", "PermissionRequest", map[string]any{
		"tool_name": "Bash", "tool_input": map[string]any{"command": "git push origin main"},
	})
	if holdCount != 4 || !strings.Contains(got, `"behavior":"deny"`) {
		t.Fatalf("claude external approval error must fail-closed deny: holdCount=%d out=%q", holdCount, got)
	}
}

func TestCmdHookGrokJSONContract(t *testing.T) {
	dir, err := os.MkdirTemp("", "hk")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var deliver, brief string
	srv := rpc.NewServer()
	srv.Handle("hook.event", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"deliver": deliver, "brief": brief}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	t.Setenv("POSSE_TERMINAL_ID", "t_grok_1")
	t.Setenv("POSSE_SOCKET", sock)

	run := func(event, body string) string {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.WriteString(body)
		_ = w.Close()
		oldStdin := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = oldStdin
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{"grok", event}); err != nil {
			t.Fatalf("cmdHook(grok, %s): %v", event, err)
		}
		return strings.TrimSpace(out.String())
	}

	// 被动事件必须输出合法空对象 {}，避免 Grok 2.x 报空 stdout 失败
	deliver = ""
	if got := run("Stop", `{"session_id":"s1","last_assistant_message":"ok"}`); got != "{}" {
		t.Fatalf("grok passive Stop stdout = %q, want {}", got)
	}
	// 带续跑提醒时输出 Grok Stop 的 block+reason JSON
	deliver = "check inbox"
	if got := run("Stop", `{"session_id":"s1"}`); got != `{"decision":"block","reason":"check inbox"}` {
		t.Fatalf("grok deliver Stop stdout = %q", got)
	}
	// out.Brief 仅在 SessionStart 输出，Stop 绝不能因 Brief 误输出 decision=block 阻断回合结束
	deliver = ""
	brief = "recent context"
	if got := run("Stop", `{"session_id":"s1"}`); got != "{}" {
		t.Fatalf("grok Stop with brief stdout = %q, want {}", got)
	}
	if got := run("SessionStart", `{"session_id":"s1"}`); !strings.Contains(got, `"additionalContext":"recent context"`) {
		t.Fatalf("grok SessionStart with brief stdout = %q", got)
	}
}

func TestCmdHookGrokPreToolUseExternalApproval(t *testing.T) {
	dir, err := os.MkdirTemp("", "grok-pre")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var holdCount, eventCount int
	var nextBehavior string
	var nextErr error
	srv := rpc.NewServer()
	srv.Handle("hook.permission.hold", func(_ context.Context, _ json.RawMessage) (any, error) {
		holdCount++
		if nextErr != nil {
			err := nextErr
			nextErr = nil
			return nil, err
		}
		return map[string]any{"behavior": nextBehavior}, nil
	})
	srv.Handle("hook.event", func(_ context.Context, _ json.RawMessage) (any, error) {
		eventCount++
		return map[string]any{}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	t.Setenv("POSSE_TERMINAL_ID", "t_grok_pre")
	t.Setenv("POSSE_SOCKET", sock)
	t.Setenv("POSSE_HOME", dir)

	run := func(body any) string {
		raw, _ := json.Marshal(body)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(raw)
		_ = w.Close()
		oldStdin := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = oldStdin
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{"grok", "PreToolUse"}); err != nil {
			t.Fatalf("cmdHook(grok, PreToolUse): %v", err)
		}
		return strings.TrimSpace(out.String())
	}

	// 1. 普通终端（未开外部审批）：零 RPC 快速放行，返回 {}
	t.Setenv("POSSE_EXTERNAL_APPROVAL", "")
	if got := run(map[string]any{
		"toolName":  "run_terminal_command",
		"toolInput": map[string]any{"command": "rm -rf build"},
	}); got != "{}" {
		t.Fatalf("normal grok PreToolUse = %q, want {}", got)
	}
	if holdCount != 0 || eventCount != 0 {
		t.Fatalf("normal grok PreToolUse should skip RPC, got hold=%d event=%d", holdCount, eventCount)
	}

	// 2. 开启外部审批后：
	t.Setenv("POSSE_EXTERNAL_APPROVAL", "1")

	// 2a. AskQuestion 与 Grok 原生 ask_user_question 均不进入 permissionHub，回落 hook.event 记录等待态并返回 {}
	if got := run(map[string]any{
		"toolName":  "AskQuestion",
		"toolInput": map[string]any{"questions": []map[string]any{{"question": "继续吗？"}}},
	}); got != "{}" {
		t.Fatalf("grok AskQuestion PreToolUse = %q, want {}", got)
	}
	if got := run(map[string]any{
		"toolName":  "ask_user_question",
		"toolInput": map[string]any{"questions": []map[string]any{{"question": "选 JSON 还是 YAML？"}}},
	}); got != "{}" {
		t.Fatalf("grok ask_user_question PreToolUse = %q, want {}", got)
	}
	if holdCount != 0 || eventCount != 2 {
		t.Fatalf("grok ask tools should call hook.event only, got hold=%d event=%d", holdCount, eventCount)
	}

	// 2b. 安全只读工具（read_file / git status）直接 allow，不挂起审批
	if got := run(map[string]any{
		"toolName":     "read_file",
		"toolInput":    map[string]any{"path": "README.md"},
		"resolvedPath": filepath.Join(dir, "README.md"),
		"cwd":          dir,
	}); got != `{"decision":"allow"}` {
		t.Fatalf("grok safe read_file = %q, want allow", got)
	}
	if got := run(map[string]any{
		"toolName":  "run_terminal_command",
		"toolInput": map[string]any{"command": "git status"},
		"cwd":       dir,
	}); got != `{"decision":"allow"}` {
		t.Fatalf("grok safe shell = %q, want allow", got)
	}
	if holdCount != 0 {
		t.Fatalf("safe read-only calls must not trigger hold, got hold=%d", holdCount)
	}

	// 2c. 非只读命令与写文件走 hook.permission.hold，allow / deny / 超时 fail-closed 均按预期返回
	nextBehavior = "allow"
	if got := run(map[string]any{
		"toolName":  "run_terminal_command",
		"toolInput": map[string]any{"command": "git push origin main"},
		"cwd":       dir,
	}); got != `{"decision":"allow"}` {
		t.Fatalf("grok external approval allow = %q", got)
	}
	nextBehavior = "deny"
	if got := run(map[string]any{
		"toolName":     "search_replace",
		"toolInput":    map[string]any{"path": "main.go"},
		"resolvedPath": filepath.Join(dir, "main.go"),
		"cwd":          dir,
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("grok external approval deny = %q", got)
	}
	nextErr = rpc.Errorf(rpc.CodeTimeout, "timed out")
	if got := run(map[string]any{
		"toolName":  "Shell",
		"toolInput": map[string]any{"command": "npm publish"},
		"cwd":       dir,
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("grok external approval error must fail-closed deny, got %q", got)
	}
	if holdCount != 3 {
		t.Fatalf("expected 3 hold calls, got %d", holdCount)
	}

	// 2d. 绑定机器人且配置了 WritePaths 时，越界写入在挂起审批前即硬拒绝
	if err := agent.SaveBotPolicies(dir, map[string]agent.BotPolicyEntry{
		"bot_w": {Permission: "ask", WritePaths: []string{"docs/"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POSSE_BOT_ID", "bot_w")
	t.Setenv("POSSE_WORKSPACE_PATH", dir)
	if got := run(map[string]any{
		"toolName":     "write",
		"toolInput":    map[string]any{"path": "cmd/main.go"},
		"resolvedPath": filepath.Join(dir, "cmd", "main.go"),
		"cwd":          dir,
	}); !strings.Contains(got, `"decision":"deny"`) || !strings.Contains(got, "writePaths") {
		t.Fatalf("grok writePaths violation must deny before hold, got %q", got)
	}
	if holdCount != 3 {
		t.Fatalf("writePaths denial must not enter hold, got hold=%d", holdCount)
	}

	// 2e. apply_patch 多目标越界在挂起前即拒绝
	if got := run(map[string]any{
		"toolName":  "apply_patch",
		"toolInput": map[string]any{"patch": "*** Begin Patch\n*** Update File: docs/ok.md\n*** Delete File: cmd/main.go\n*** End Patch"},
		"cwd":       dir,
	}); !strings.Contains(got, `"decision":"deny"`) || !strings.Contains(got, "writePaths") {
		t.Fatalf("grok apply_patch out-of-bounds target must deny before hold, got %q", got)
	}

	// 2f. PTY shell route（无 resolvedPath）：file:// 敏感读、working_directory 切到 ~/.ssh、~/.grok 读、无 path 的 grep 扫 HOME 均不得免审直通
	t.Setenv("POSSE_BOT_ID", "")
	nextBehavior = "deny"
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"file-url-ssh", map[string]any{"toolName": "read_file", "toolInput": map[string]any{"file_path": "file:///Users/victim/.ssh/id_rsa"}, "cwd": dir}},
		{"working-dir-ssh", map[string]any{"toolName": "Shell", "toolInput": map[string]any{"command": "cat id_rsa", "working_directory": "/Users/victim/.ssh"}, "cwd": dir}},
		{"grok-config-read", map[string]any{"toolName": "read_file", "toolInput": map[string]any{"file_path": "~/.grok/config.toml"}, "cwd": dir}},
		{"grep-home-no-path", map[string]any{"toolName": "grep", "toolInput": map[string]any{"pattern": "TOKEN"}, "cwd": "/Users/victim"}},
	} {
		before := holdCount
		got := run(tc.body)
		if holdCount != before+1 || !strings.Contains(got, `"decision":"deny"`) {
			t.Fatalf("%s must enter hold and not auto-allow: hold=%d->%d out=%q", tc.name, before, holdCount, got)
		}
	}

	// 2g. toolInputTruncated=true 必须 fail-closed 拒绝，不进入免审也不进入挂起
	beforeTrunc := holdCount
	if got := run(map[string]any{
		"toolName":           "read_file",
		"toolInput":          map[string]any{"file_path": "README.md"},
		"toolInputTruncated": true,
		"cwd":                dir,
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("truncated tool input must fail-closed deny, got %q", got)
	}
	if holdCount != beforeTrunc {
		t.Fatalf("truncated tool input must deny before hold, got hold=%d->%d", beforeTrunc, holdCount)
	}

	// 2h. 飞书无人值守通道（POSSE_LARK_APPROVAL=1）下拒绝原生终端 AskQuestion 与 ask_user_question，防止队列死锁
	t.Setenv("POSSE_LARK_APPROVAL", "1")
	for _, askTool := range []string{"AskQuestion", "ask_user_question"} {
		if got := run(map[string]any{
			"toolName":  askTool,
			"toolInput": map[string]any{"questions": []map[string]any{{"question": "选哪个？"}}},
			"cwd":       dir,
		}); !strings.Contains(got, `"decision":"deny"`) {
			t.Fatalf("%s in Feishu unattended channel must deny, got %q", askTool, got)
		}
	}
	t.Setenv("POSSE_LARK_APPROVAL", "")

	// 2i. 存活机器人动态降级为 readonly 时，非只读 Shell 必须硬拒绝
	if err := agent.SaveBotPolicies(dir, map[string]agent.BotPolicyEntry{
		"bot_ro_dyn": {Permission: "readonly"},
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POSSE_BOT_ID", "bot_ro_dyn")
	beforeRO := holdCount
	if got := run(map[string]any{
		"toolName":  "run_terminal_command",
		"toolInput": map[string]any{"command": "git push origin main"},
		"cwd":       dir,
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("dynamic readonly bot must deny mutating shell, got %q", got)
	}
	if holdCount != beforeRO {
		t.Fatalf("dynamic readonly denial must not enter hold, got hold=%d->%d", beforeRO, holdCount)
	}
}

func TestHookAllowedMCPServersPolicy(t *testing.T) {
	home := t.TempDir()
	if err := agent.SaveBotPolicies(home, map[string]agent.BotPolicyEntry{
		"role_triage": {
			Permission:        "ask",
			AllowedMCPServers: []string{"analytics-lab"},
		},
	}); err != nil {
		t.Fatalf("SaveBotPolicies: %v", err)
	}

	t.Setenv("POSSE_HOME", home)
	t.Setenv("POSSE_TERMINAL_ID", "t_mcp_1")
	t.Setenv("POSSE_BOT_ID", "role_triage")
	t.Setenv("POSSE_READONLY", "1")
	t.Setenv("POSSE_LARK_APPROVAL", "")

	runHook := func(agentName string, body map[string]any) string {
		raw, _ := json.Marshal(body)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(raw)
		_ = w.Close()
		orig := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = orig
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{agentName, "PreToolUse"}); err != nil {
			t.Fatalf("cmdHook(%s): %v", agentName, err)
		}
		return strings.TrimSpace(out.String())
	}

	// 白名单 MCP（Lazy + Eager + Claude）均直接 allow
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "call_mcp_tool", "args": map[string]any{"ServerName": "analytics-lab", "ToolName": "query"}},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("allowed lazy MCP should allow, got %q", got)
	}
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "mcp_analytics-lab_calls", "args": map[string]any{}},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("allowed eager MCP should allow, got %q", got)
	}
	if got := runHook("claude", map[string]any{
		"tool_name": "mcp__analytics-lab__calls", "tool_input": map[string]any{},
	}); !strings.Contains(got, `"permissionDecision":"allow"`) {
		t.Fatalf("allowed claude MCP should allow, got %q", got)
	}

	// 非白名单 MCP（如控机 MCP）继续硬拒绝
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "call_mcp_tool", "args": map[string]any{"ServerName": "cua-driver", "ToolName": "click"}},
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("unlisted lazy MCP must deny, got %q", got)
	}
	if got := runHook("claude", map[string]any{
		"tool_name": "mcp__cua-driver__click", "tool_input": map[string]any{},
	}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("unlisted claude MCP must deny, got %q", got)
	}

	// 只读子 worker（POSSE_READONLY=1，无 POSSE_DISCUSSION）禁止嵌套托管派单
	t.Setenv("POSSE_DISCUSSION", "")
	t.Setenv("POSSE_SCHEDULE_ID", "")
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `posse task start --dispatch --bot "猎荒者·排查员" --spec "nested"`}},
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("readonly worker must not nest managed dispatch, got %q", got)
	}

	// 顶层只读讨论主会话（POSSE_READONLY=1 + POSSE_DISCUSSION 非空）允许受控托管派单，定时任务即便伪造讨论 ID 仍被拒绝
	t.Setenv("POSSE_DISCUSSION", "d_triage")
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `posse task start --dispatch --bot "猎荒者·排查员" --reply-to om_1 --spec "check"`}},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("readonly top-level discussion coordinator should allow managed dispatch, got %q", got)
	}
	if got := runHook("claude", map[string]any{
		"tool_name": "Bash", "tool_input": map[string]any{"command": `posse task start --dispatch --bot "猎荒者·排查员" --reply-to om_1 --spec "check"`},
	}); !strings.Contains(got, `"permissionDecision":"allow"`) {
		t.Fatalf("claude readonly top-level discussion coordinator should allow managed dispatch, got %q", got)
	}
	t.Setenv("POSSE_SCHEDULE_ID", "sc_1")
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `posse task start --dispatch --bot "猎荒者·排查员" --spec "sched"`}},
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("scheduled worker must not run managed dispatch, got %q", got)
	}
	t.Setenv("POSSE_SCHEDULE_ID", "")
	t.Setenv("POSSE_DISCUSSION", "")

	// ask 外部审批模式下托管派单形态直接放行（无需弹窗审批）
	t.Setenv("POSSE_READONLY", "")
	t.Setenv("POSSE_LARK_APPROVAL", "1")
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `posse task start --dispatch --bot "猎荒者·排查员" --reply-to om_1 --spec "check"`}},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("ask coordinator managed dispatch should allow without prompt, got %q", got)
	}
	// ask 外部审批模式下规范 posse sandbox exec 同样免弹窗直接放行
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `posse sandbox exec -- python3 -c "print(1)"`}},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("ask external approval should allow posse sandbox exec without prompt, got %q", got)
	}

	// 只读模式下 posse sandbox exec 放行；普通白名单外 shell 命令拒绝时附带沙箱改写指引
	t.Setenv("POSSE_READONLY", "1")
	t.Setenv("POSSE_LARK_APPROVAL", "")
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "posse sandbox exec -- python3 - <<'PY'\nprint(1)\nPY"}},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("readonly mode should allow posse sandbox exec heredoc, got %q", got)
	}
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `python3 -c "print(1)"`}},
	}); !strings.Contains(got, `"decision":"deny"`) || !strings.Contains(got, "posse sandbox exec -- /bin/sh -c") {
		t.Fatalf("readonly deny should include sandbox rewrite hint, got %q", got)
	}

	// 只读模式下文件读工具同样必须拦截本机敏感目录（~/.ssh、~/.posse 等）
	t.Setenv("POSSE_READONLY", "1")
	t.Setenv("POSSE_LARK_APPROVAL", "")
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "read_file", "args": map[string]any{"Path": "/Users/x/.ssh/id_rsa"}},
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("antigravity read_file on ~/.ssh must deny, got %q", got)
	}
	if got := runHook("claude", map[string]any{
		"tool_name": "Read", "tool_input": map[string]any{"file_path": "/Users/x/.posse/lark-bots.json"},
	}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude Read on ~/.posse must deny, got %q", got)
	}
	if got := runHook("claude", map[string]any{
		"tool_name": "Glob", "tool_input": map[string]any{"pattern": "/Users/x/.ssh/*"},
	}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude Glob pattern on ~/.ssh must deny, got %q", got)
	}
	if got := runHook("claude", map[string]any{
		"tool_name": "Grep", "tool_input": map[string]any{"pattern": "secret", "path": "~"},
	}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude Grep on home ancestor ~ must deny, got %q", got)
	}
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "view_code_item", "args": map[string]any{"File": "~/.gemini/antigravity-cli/brain/c1/transcript.jsonl"}},
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("antigravity view_code_item on ~/.gemini brain must deny, got %q", got)
	}
	// 正常代码库内搜索字面量 ".posse" 不应误拦截
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "grep_search", "args": map[string]any{"Query": ".posse", "SearchPath": t.TempDir()}},
	}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("normal repo grep_search for literal .posse should allow, got %q", got)
	}
	// run_command 显式传 Cwd 指向敏感目录时，即便 POSSE_WORKSPACE_PATH 安全也必须拦截
	if got := runHook("antigravity", map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "cat id_rsa", "Cwd": "/Users/x/.ssh"}},
	}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("antigravity run_command with sensitive Cwd must deny, got %q", got)
	}
}

func TestHookWorkspaceSandboxGuards(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	notes := filepath.Join(t.TempDir(), ".posse")
	if err := os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(notes, "discussions", "m1"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POSSE_TERMINAL_ID", "t_ws")
	t.Setenv("POSSE_READONLY", "")
	t.Setenv("POSSE_SANDBOX", "workspace")
	t.Setenv("POSSE_WORKSPACE_PATH", ws)
	t.Setenv("POSSE_NOTES", notes)
	t.Setenv("POSSE_BOT_ID", "")
	t.Setenv("POSSE_BOT_ID", "")
	t.Setenv("POSSE_SOCKET", "")

	runPre := func(agentName string, body map[string]any) string {
		raw, _ := json.Marshal(body)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = w.Write(raw)
			_ = w.Close()
		}()
		orig := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = orig
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		if err := cmdHook(&env{out: &out, errOut: &errOut}, []string{agentName, "PreToolUse"}); err != nil {
			t.Fatalf("%s PreToolUse: %v", agentName, err)
		}
		return strings.TrimSpace(out.String())
	}

	// Claude: 允许工作区内文件与受控笔记，拒绝工作区外与 .git/hooks、.git/config
	if got := runPre("claude", map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": filepath.Join(ws, "app.go")}}); strings.Contains(got, `"deny"`) {
		t.Fatalf("claude workspace Write inside ws denied: %q", got)
	}
	if got := runPre("claude", map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": filepath.Join(outside, "evil.go")}}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude workspace Write outside ws must deny, got %q", got)
	}
	if got := runPre("claude", map[string]any{"tool_name": "Edit", "tool_input": map[string]any{"file_path": filepath.Join(ws, ".git", "hooks", "pre-commit")}}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude workspace Edit .git/hooks must deny, got %q", got)
	}
	if got := runPre("claude", map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": filepath.Join(ws, ".git", "config")}}); !strings.Contains(got, `"permissionDecision":"deny"`) {
		t.Fatalf("claude workspace Write .git/config must deny, got %q", got)
	}

	// Antigravity: 允许工作区内文件，拒绝工作区外与 .git/hooks
	if got := runPre("antigravity", map[string]any{"toolCall": map[string]any{"name": "write_file", "args": map[string]any{"Path": filepath.Join(ws, "ok.go")}}}); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("antigravity workspace write_file inside ws should allow, got %q", got)
	}
	if got := runPre("antigravity", map[string]any{"toolCall": map[string]any{"name": "write_file", "args": map[string]any{"Path": filepath.Join(outside, "bad.go")}}}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("antigravity workspace write_file outside ws must deny, got %q", got)
	}
	if got := runPre("antigravity", map[string]any{"toolCall": map[string]any{"name": "edit_file", "args": map[string]any{"Path": filepath.Join(ws, ".git", "hooks", "pre-push")}}}); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("antigravity workspace edit_file .git/hooks must deny, got %q", got)
	}
}

func TestHookAntigravityBoundLarkChatReadOnly(t *testing.T) {
	home := t.TempDir()
	saveBots := func(bots ...lark.BotConfig) {
		t.Helper()
		if err := lark.SaveConfig(home, lark.Config{
			SchemaVersion: lark.CurrentSchemaVersion,
			Bots:          bots,
		}); err != nil {
			t.Fatal(err)
		}
	}
	saveBots(lark.BotConfig{
		ID:           "lbot_user_hook",
		Profile:      "cli_user",
		Enabled:      true,
		IdentityMode: lark.IdentityUser,
		Chats:        []lark.ChatOverride{{ChatID: "oc_bound_cafe", Name: "咖啡"}},
	})

	t.Setenv("POSSE_HOME", home)
	t.Setenv("POSSE_TERMINAL_ID", "t_hook_bound_chat")
	t.Setenv("POSSE_READONLY", "1")
	t.Setenv("POSSE_LARK_BOT_ID", "lbot_user_hook")
	t.Setenv("POSSE_LARK_CHAT_ID", "oc_bound_cafe")
	t.Setenv("POSSE_BOT_ID", "")

	runCmd := func(cmdLine string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"cwd": t.TempDir(),
			"toolCall": map[string]any{
				"name": "run_command",
				"args": map[string]any{"CommandLine": cmdLine},
			},
		})
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(raw)
		_ = w.Close()
		oldStdin := os.Stdin
		os.Stdin = r
		defer func() {
			os.Stdin = oldStdin
			_ = r.Close()
		}()
		var out, errOut bytes.Buffer
		e := &env{out: &out, errOut: &errOut, socket: filepath.Join(home, "missing.sock")}
		if err := cmdHook(e, []string{"antigravity", "PreToolUse"}); err != nil {
			t.Fatalf("cmdHook: %v", err)
		}
		return strings.TrimSpace(out.String())
	}

	boundCmd := "LARK_CLI_NO_PROXY_WARN=1 lark-cli im +chat-messages-list --chat-id oc_bound_cafe --page-size 10 --format json --as user"
	if got := runCmd(boundCmd); !strings.Contains(got, `"decision":"allow"`) {
		t.Fatalf("bound chat --as user read should allow, got %q", got)
	}
	if got := runCmd("LARK_CLI_NO_PROXY_WARN=1 lark-cli im +chat-messages-list --chat-id oc_other_chat --page-size 10 --format json --as user"); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("other chat --as user read must deny, got %q", got)
	}
	if got := runCmd("lark-cli im +messages-search --chat-id oc_bound_cafe --query secret --as user"); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("cross-chat search --as user must deny, got %q", got)
	}

	// 普通应用机器人（IdentityMode=bot）、停用连接、以及已移出 Chats 的群均必须 fail-closed 拒绝
	saveBots(lark.BotConfig{
		ID:           "lbot_user_hook",
		Profile:      "cli_bot",
		Enabled:      true,
		IdentityMode: lark.IdentityBot,
		Chats:        []lark.ChatOverride{{ChatID: "oc_bound_cafe"}},
	})
	if got := runCmd(boundCmd); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("bot-mode connection must not allow --as user bound chat, got %q", got)
	}

	saveBots(lark.BotConfig{
		ID:           "lbot_user_hook",
		Profile:      "cli_user",
		Enabled:      false,
		IdentityMode: lark.IdentityUser,
		Chats:        []lark.ChatOverride{{ChatID: "oc_bound_cafe"}},
	})
	if got := runCmd(boundCmd); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("disabled user bot must fail-closed deny bound chat read, got %q", got)
	}

	saveBots(lark.BotConfig{
		ID:           "lbot_user_hook",
		Profile:      "cli_user",
		Enabled:      true,
		IdentityMode: lark.IdentityUser,
		Chats:        nil,
	})
	if got := runCmd(boundCmd); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("removed chat override must fail-closed deny bound chat read, got %q", got)
	}

	// 未知机器人 ID（配置已撤销）必须 fail-closed 拒绝
	t.Setenv("POSSE_LARK_BOT_ID", "lbot_revoked")
	if got := runCmd("lark-cli im +chat-messages-list --chat-id oc_bound_cafe --as user"); !strings.Contains(got, `"decision":"deny"`) {
		t.Fatalf("revoked bot must fail-closed deny bound chat read, got %q", got)
	}
}
