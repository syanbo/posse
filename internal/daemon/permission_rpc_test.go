package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/sandbox"
	"posse/internal/store"
)

func TestPermissionDecideRejectsTerminalPeer(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	// 放入一条挂起的工具权限审批
	req := PermRequest{
		ID:         "perm_test_1",
		TerminalID: s.ID,
		Agent:      "claude",
		Tool:       "Bash",
		Summary:    "rm -rf /tmp/demo",
		CreatedAt:  time.Now(),
	}
	ch := make(chan permOutcome, 1)
	d.perms.mu.Lock()
	if d.perms.waits == nil {
		d.perms.waits = map[string]*permWaiter{}
	}
	d.perms.waits[req.ID] = &permWaiter{req: req, ch: ch, isDiscussion: true}
	d.perms.mu.Unlock()

	raw, _ := json.Marshal(map[string]string{"permId": req.ID, "behavior": "allow"})

	// 1. 终端子进程（即便未传 caller）调用 discussion.permission.decide 与 permission.decide 都必须返回 permission_denied
	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	for _, fn := range []struct {
		name string
		call func(context.Context, json.RawMessage) (any, error)
	}{
		{"discussion.permission.decide", d.discPermissionDecide},
		{"permission.decide", d.permissionDecide},
	} {
		_, err := fn.call(termCtx, raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("%s from terminal peer = %v, want permission_denied", fn.name, err)
		}
	}

	// 2. permission.list 可见该挂起项
	listRaw, _ := json.Marshal(map[string]any{"terminal": s.ID})
	listRes, err := d.permissionList(termCtx, listRaw)
	if err != nil {
		t.Fatalf("permission.list: %v", err)
	}
	pending := listRes.(map[string]any)["pending"].([]PermRequest)
	if len(pending) != 1 || pending[0].ID != req.ID {
		t.Fatalf("pending = %+v, want [%s]", pending, req.ID)
	}

	// 3. 非终端进程（模拟本机 GUI / 人工终端外调用）可正常裁决
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())
	decRes, err := d.permissionDecide(guiCtx, raw)
	if err != nil {
		t.Fatalf("permission.decide from GUI peer: %v", err)
	}
	if decided, _ := decRes.(map[string]any)["decided"].(bool); !decided {
		t.Fatalf("decided = %v, want true", decRes)
	}
	select {
	case out := <-ch:
		if out.behavior != "allow" || out.source != "desktop" {
			t.Fatalf("outcome = %+v, want allow/desktop", out)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for permission outcome")
	}

	// 4. 已裁决记录可通过 permission.list --resolved 查到
	resRaw, _ := json.Marshal(map[string]any{"terminal": s.ID, "resolved": true})
	resList, err := d.permissionList(guiCtx, resRaw)
	if err != nil {
		t.Fatalf("permission.list resolved: %v", err)
	}
	resolved := resList.(map[string]any)["resolved"].([]ResolvedPerm)
	if len(resolved) != 1 || resolved[0].ID != req.ID || resolved[0].Behavior != "allow" {
		t.Fatalf("resolved = %+v, want [%s allow]", resolved, req.ID)
	}
}

func TestBotSkipEscalationRejectedFromTerminalPeer(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 启动一个普通非只读托管终端，模拟终端内运行的 agent
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())

	// 1. 终端子进程禁止新建 permission=skip 的机器人
	_, err = d.botSave(termCtx, roleStage1JSON(t, botSaveParams{
		Name:       "SkipBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal creating skip bot = %v, want permission_denied", err)
	}

	// 2. 终端子进程可创建 ask 机器人，但禁止将其提权到 skip
	askRes, err := d.botSave(termCtx, roleStage1JSON(t, botSaveParams{
		Name:       "AskBot",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatalf("terminal creating ask bot: %v", err)
	}
	askBot := askRes.(botSaveResult).Bot

	_, err = d.botSave(termCtx, roleStage1JSON(t, botSaveParams{
		ID:         askBot.ID,
		Name:       askBot.Name,
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal escalating ask->skip = %v, want permission_denied", err)
	}

	// 3. 人工/GUI 可创建 skip 机器人；此后终端子进程修改其描述（保持 skip）或降权到 ask 均允许
	skipRes, err := d.botSave(guiCtx, roleStage1JSON(t, botSaveParams{
		Name:       "HumanSkipBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	if err != nil {
		t.Fatalf("GUI creating skip bot: %v", err)
	}
	skipBot := skipRes.(botSaveResult).Bot

	if _, err := d.botSave(termCtx, roleStage1JSON(t, botSaveParams{
		ID:          skipBot.ID,
		Name:        skipBot.Name,
		Description: "updated by agent",
		Agent:       "claude",
		Permission:  store.BotPermSkip,
	})); err != nil {
		t.Fatalf("terminal editing non-permission field on existing skip bot failed: %v", err)
	}
	if _, err := d.botSave(termCtx, roleStage1JSON(t, botSaveParams{
		ID:         skipBot.ID,
		Name:       skipBot.Name,
		Agent:      "claude",
		Permission: store.BotPermAsk,
	})); err != nil {
		t.Fatalf("terminal downgrading skip->ask failed: %v", err)
	}

	// 4. bot.chat.config：终端子进程禁止将 ask 机器人直聊提权到 skip，GUI 允许
	openRaw, _ := json.Marshal(map[string]any{"bot": askBot.ID, "workspaceId": w.ID})
	openRes, err := d.botChatOpen(guiCtx, openRaw)
	if err != nil {
		t.Fatalf("botChatOpen: %v", err)
	}
	discKey := openRes.(map[string]any)["discussion"].(store.Discussion).Key

	escRaw, _ := json.Marshal(map[string]any{"discussion": discKey, "permission": store.BotPermSkip})
	_, err = d.botChatConfig(termCtx, escRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal escalating bot chat to skip = %v, want permission_denied", err)
	}
	if _, err := d.botChatConfig(guiCtx, escRaw); err != nil {
		t.Fatalf("GUI escalating bot chat to skip failed: %v", err)
	}
}

type raceTestPermWatcher struct {
	hub *permissionHub
	won bool
}

func (w *raceTestPermWatcher) WatchPermission(req PermRequest) bool {
	// 模拟飞书卡片已送达但发卡 CLI 尚未返回时用户抢先点击「允许」
	w.won = w.hub.Decide(req.ID, "allow", "feishu")
	return true
}

func (w *raceTestPermWatcher) PermissionResolved(string, string, string) {}

func TestPermissionHoldRegistersBeforeNotify(t *testing.T) {
	hub := &permissionHub{timeout: 5 * time.Second}
	watcher := &raceTestPermWatcher{hub: hub}
	hub.SetWatcher(watcher)

	got := hub.Hold(
		context.Background(),
		"t_race",
		"claude",
		json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`),
		nil,
		nil,
	)
	if !watcher.won {
		t.Fatal("Decide called during WatchPermission returned false; waiter was not registered before notify")
	}
	if got != "allow" {
		t.Fatalf("Hold returned %q, want allow", got)
	}
}

func TestNoSessionRuleForDangerousCommands(t *testing.T) {
	noRuleCmds := []string{
		"rm a.txt",
		"rm -rf /tmp/demo",
		"mv a b",
		"cp a b",
		"ssh prod reboot",
		"scp a.txt prod:/tmp/",
		"chmod 777 script.sh",
		"kill -9 1234",
		"launchctl unload foo.plist",
		"git push origin main",
		"git push --force origin main",
		"git reset --hard HEAD~1",
		"git clean -fd",
		"lark-cli im +messages-send --chat-id oc_1 --text hi --as bot",
		"lark-cli base +record-delete --base-token b --table-id t --record-id r --as user",
	}
	for _, cmd := range noRuleCmds {
		keys, lbl := deriveCommandRuleKeysWithRoots(cmd, agent.ScratchRoots{})
		if len(keys) != 0 || lbl != "" {
			t.Errorf("dangerous command %q unexpectedly produced session rule keys=%v label=%q", cmd, keys, lbl)
		}
	}

	keys, lbl := deriveCommandRuleKeysWithRoots("go test ./...", agent.ScratchRoots{})
	if len(keys) != 1 || keys[0] != "cmd:go test" || lbl != "go test" {
		t.Fatalf("safe command rule = (%v, %q), want ([cmd:go test], go test)", keys, lbl)
	}
}

type capturePermWatcher struct {
	reqs     chan PermRequest
	resolved chan string
}

func (w *capturePermWatcher) WatchPermission(req PermRequest) bool {
	if w.reqs != nil {
		w.reqs <- req
	}
	return true
}

func (w *capturePermWatcher) PermissionResolved(reqID, behavior, source string) {
	if w.resolved != nil {
		w.resolved <- reqID + ":" + behavior + ":" + source
	}
}

func TestPermissionAllowRoundFourTupleAndDangerousGuard(t *testing.T) {
	hub := &permissionHub{timeout: 5 * time.Second}
	watcher := &capturePermWatcher{
		reqs:     make(chan PermRequest, 8),
		resolved: make(chan string, 8),
	}
	hub.SetWatcher(watcher)

	curCtx := execPermContext{ExecID: "x_round_1", RunGen: 1, CallerOpenID: "ou_owner", Trust: store.TrustOwner}
	hub.SetExecContextResolver(func(string) execPermContext { return curCtx })

	// 1. 同一主人轮次并行挂起两个非高危请求；对第一个点 allow_round，应同时放行第二个并允许同轮后续非高危请求秒通过
	res1 := make(chan string, 1)
	res2 := make(chan string, 1)
	go func() {
		res1 <- hub.Hold(context.Background(), "t_r", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"posse task show k_1 && go test ./..."}}`), nil, nil)
	}()
	req1 := <-watcher.reqs
	if !req1.AllowRoundEligible {
		t.Fatal("owner non-dangerous request should be allow_round eligible")
	}
	if len(req1.BlockedSegments) != 1 || req1.BlockedSegments[0] != "go test ./..." {
		t.Fatalf("BlockedSegments = %v, want [go test ./...]", req1.BlockedSegments)
	}

	go func() {
		res2 <- hub.Hold(context.Background(), "t_r", "claude",
			json.RawMessage(`{"tool_name":"Edit","tool_input":{"file_path":"a.go"}}`), nil, nil)
	}()
	req2 := <-watcher.reqs
	if !req2.AllowRoundEligible {
		t.Fatal("second owner non-dangerous request should be allow_round eligible")
	}

	if !hub.Decide(req1.ID, "allow_round", "feishu") {
		t.Fatal("Decide allow_round returned false")
	}
	if got := <-res1; got != "allow" {
		t.Fatalf("req1 result = %q, want allow", got)
	}
	if got := <-res2; got != "allow" {
		t.Fatalf("sibling req2 result = %q, want allow", got)
	}

	// 同轮第三个非高危请求应直接秒放行（不再发给 watcher）
	if got := hub.Hold(context.Background(), "t_r", "claude",
		json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil); got != "allow" {
		t.Fatalf("third same-round call returned %q, want allow", got)
	}
	select {
	case extra := <-watcher.reqs:
		t.Fatalf("unexpected WatchPermission for round-allowed call: %+v", extra)
	default:
	}

	// 2. 同轮高危命令（如 rm -rf）绝不因 allow_round 豁免，仍必须弹审批
	resDanger := make(chan string, 1)
	go func() {
		resDanger <- hub.Hold(context.Background(), "t_r", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/demo"}}`), nil, nil)
	}()
	reqDanger := <-watcher.reqs
	if reqDanger.AllowRoundEligible {
		t.Fatal("dangerous rm command must not be allow_round eligible")
	}
	hub.Decide(reqDanger.ID, "deny", "feishu")
	if got := <-resDanger; got != "deny" {
		t.Fatalf("dangerous call result = %q, want deny", got)
	}

	// 3. 切到下一轮（execID 改变）或切为外部同事轮次：allow_round 失效，且外部轮次不可授予 allow_round
	curCtx = execPermContext{ExecID: "x_round_2", RunGen: 1, CallerOpenID: "ou_colleague", Trust: store.TrustExternal}
	resExt := make(chan string, 1)
	go func() {
		resExt <- hub.Hold(context.Background(), "t_r", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil)
	}()
	reqExt := <-watcher.reqs
	if reqExt.AllowRoundEligible {
		t.Fatal("external caller round must never be allow_round eligible")
	}
	// 即使误传 allow_round 给外部轮次，也只能降级为单次 allow，后续调用仍需审批
	hub.Decide(reqExt.ID, "allow_round", "feishu")
	if got := <-resExt; got != "allow" {
		t.Fatalf("external downgraded allow_round = %q, want allow", got)
	}
	resExt2 := make(chan string, 1)
	go func() {
		resExt2 <- hub.Hold(context.Background(), "t_r", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil)
	}()
	reqExt2 := <-watcher.reqs
	hub.Decide(reqExt2.ID, "deny", "feishu")
	if got := <-resExt2; got != "deny" {
		t.Fatalf("second external call must not inherit allow_round, got %q", got)
	}
}

func TestPermissionSessionRulesIsolatedByTrust(t *testing.T) {
	hub := &permissionHub{timeout: 5 * time.Second}
	watcher := &capturePermWatcher{reqs: make(chan PermRequest, 4)}
	hub.SetWatcher(watcher)

	curCtx := execPermContext{ExecID: "x_owner", RunGen: 1, CallerOpenID: "ou_owner", Trust: store.TrustOwner}
	hub.SetExecContextResolver(func(string) execPermContext { return curCtx })

	// 主人轮次点 allow_session 放行 go test
	resOwner := make(chan string, 1)
	go func() {
		resOwner <- hub.Hold(context.Background(), "t_iso", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil)
	}()
	reqOwner := <-watcher.reqs
	hub.Decide(reqOwner.ID, "allow_session", "feishu")
	if got := <-resOwner; got != "allow" {
		t.Fatalf("owner allow_session = %q, want allow", got)
	}
	// 同一终端主人再次调用秒通过
	if got := hub.Hold(context.Background(), "t_iso", "claude",
		json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil); got != "allow" {
		t.Fatalf("owner cached session rule = %q, want allow", got)
	}

	// 同一终端切为外部同事触发：绝不复用主人的 sessionRules，必须重新触发审批
	curCtx = execPermContext{ExecID: "x_ext", RunGen: 1, CallerOpenID: "ou_colleague", Trust: store.TrustExternal}
	resExt := make(chan string, 1)
	go func() {
		resExt <- hub.Hold(context.Background(), "t_iso", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil)
	}()
	reqExt := <-watcher.reqs
	hub.Decide(reqExt.ID, "deny", "feishu")
	if got := <-resExt; got != "deny" {
		t.Fatalf("external call on same terminal must not reuse owner session rule, got %q", got)
	}
}

func TestDangerousBypassGuardsAndRoundRulesPruning(t *testing.T) {
	hub := &permissionHub{timeout: 5 * time.Second}
	watcher := &capturePermWatcher{reqs: make(chan PermRequest, 8)}
	hub.SetWatcher(watcher)

	curCtx := execPermContext{
		ExecID:       "x_guard_1",
		RunGen:       1,
		CallerOpenID: "ou_owner",
		Trust:        store.TrustOwner,
		OwnerBypass:  true,
	}
	hub.SetExecContextResolver(func(string) execPermContext { return curCtx })

	dangerousPayloads := []struct {
		name    string
		payload string
	}{
		{"git -C push", `{"tool_name":"Bash","tool_input":{"command":"git -C /tmp/repo push --force"}}`},
		{"env rm", `{"tool_name":"Bash","tool_input":{"command":"env rm -rf /tmp/x"}}`},
		{"command rm", `{"tool_name":"Bash","tool_input":{"command":"command rm -rf /tmp/x"}}`},
		{"bash -c", `{"tool_name":"Bash","tool_input":{"command":"bash -c 'git push --force'"}}`},
		{"find -delete", `{"tool_name":"Bash","tool_input":{"command":"find . -delete"}}`},
		{"write zshrc", `{"tool_name":"Write","tool_input":{"file_path":"~/.zshrc"}}`},
		{"write git hook", `{"tool_name":"Write","tool_input":{"file_path":"/tmp/repo/.git/hooks/pre-commit"}}`},
		{"write ssh auth keys", `{"tool_name":"Write","tool_input":{"file_path":"~/.ssh/authorized_keys"}}`},
	}

	for _, tc := range dangerousPayloads {
		t.Run(tc.name, func(t *testing.T) {
			res := make(chan string, 1)
			go func() {
				res <- hub.Hold(context.Background(), "t_guard", "claude", json.RawMessage(tc.payload), nil, nil)
			}()
			req := <-watcher.reqs
			if !req.RoundDangerous || req.AllowRoundEligible {
				t.Fatalf("%s must be RoundDangerous and not allow_round eligible, got %+v", tc.name, req)
			}
			if len(req.RuleKeys) != 0 {
				t.Fatalf("%s must not generate allow_session rule keys, got %v", tc.name, req.RuleKeys)
			}
			hub.Decide(req.ID, "deny", "feishu")
			if got := <-res; got != "deny" {
				t.Fatalf("%s result = %q, want deny", tc.name, got)
			}
		})
	}

	// 验证轮次切换时自动清理旧 roundRules，防止长期复用终端 map 累积
	curCtx.OwnerBypass = false
	curCtx.ExecID = "x_prune_1"
	res := make(chan string, 1)
	go func() {
		res <- hub.Hold(context.Background(), "t_prune", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil)
	}()
	req := <-watcher.reqs
	hub.Decide(req.ID, "allow_round", "feishu")
	<-res
	hub.mu.Lock()
	if len(hub.roundRules) != 1 {
		hub.mu.Unlock()
		t.Fatalf("expected 1 round rule, got %d", len(hub.roundRules))
	}
	hub.mu.Unlock()

	curCtx.ExecID = "x_prune_2"
	res2 := make(chan string, 1)
	go func() {
		res2 <- hub.Hold(context.Background(), "t_prune", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil)
	}()
	req2 := <-watcher.reqs
	hub.Decide(req2.ID, "deny", "feishu")
	<-res2
	hub.mu.Lock()
	gotLen := len(hub.roundRules)
	hub.mu.Unlock()
	if gotLen != 0 {
		t.Fatalf("expected stale roundRules for x_prune_1 to be pruned on x_prune_2, got %d", gotLen)
	}
}

func TestBotPresetsAndDiscussionMemberSkipEscalationRejectedFromTerminal(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()

	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())

	// 1. bot.presets 禁止托管终端新建 permission=skip 机器人
	presetRaw, _ := json.Marshal(map[string]any{
		"bots": []map[string]any{
			{"name": "PresetSkip", "agent": "claude", "permission": store.BotPermSkip},
		},
	})
	_, err = d.botPresets(termCtx, presetRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("botPresets(skip) from terminal peer = %v, want permission_denied", err)
	}

	// 2. 已有 ask 成员后，托管终端禁止通过 discussion.member.update 提权到 skip
	mem := addMemberWith(t, d, disc, store.Member{
		Name:        "AskMem",
		Agent:       "claude",
		WorkspaceID: w.ID,
		Permission:  store.BotPermAsk,
	})
	_ = guiCtx

	updSkipRaw, _ := json.Marshal(map[string]any{
		"member":     mem.ID,
		"permission": store.BotPermSkip,
		"applyNow":   true,
	})
	_, err = d.discMemberUpdate(termCtx, updSkipRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("discMemberUpdate(ask->skip) from terminal peer = %v, want permission_denied", err)
	}
}

func TestPermissionParseUsesWorkspaceNotDaemonPosseCWD(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("POSSE_WORKSPACE_PATH", "")
	posseHome := filepath.Join(home, ".posse")
	ws := filepath.Join(home, "works")
	if err := os.MkdirAll(posseHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	// 复现生产常驻进程冷启动与热交接时的真实 cwd=~/.posse
	t.Chdir(posseHome)

	payload, _ := json.Marshal(map[string]any{
		"toolCall": map[string]any{
			"name": "run_command",
			"args": map[string]any{
				"CommandLine": `go test ./... | jq -r '.Action' | grep -E "PASS|FAIL" | head -n 5`,
			},
		},
	})
	roots := agent.ScratchRoots{ReadOnlyHosts: []string{"gitlab.corp.laoyuegou.com"}}
	tool, _, fullCmd, blockedSegs, ruleKeys, ruleLabel, args, baseDir := parsePermPayloadDetailed("antigravity", payload, ws, roots)
	if tool != "run_command" {
		t.Fatalf("tool = %q, want run_command", tool)
	}
	if len(blockedSegs) != 1 || blockedSegs[0] != "go test ./..." {
		t.Fatalf("blockedSegs = %v, want [go test ./...]", blockedSegs)
	}
	if len(ruleKeys) != 1 || ruleKeys[0] != "cmd:go test" || ruleLabel != "go test" {
		t.Fatalf("rule = (%v, %q), want ([cmd:go test], go test)", ruleKeys, ruleLabel)
	}
	if isDangerousForRoundAllow(tool, fullCmd, args, baseDir, roots) {
		t.Fatal("non-dangerous go test pipeline should not be marked roundDangerous when daemon cwd is ~/.posse")
	}

	// ~/Posse/worktrees 目录下的普通代码文件写入不被误判为敏感点目录写入，
	// 但 .git/hooks、软链逃逸以及历史 ~/.posse/worktrees 写入均必须拦截
	wt := filepath.Join(home, "Posse", "worktrees", "proj", "feat")
	legacyWT := filepath.Join(posseHome, "worktrees", "proj", "feat")
	for _, dir := range []string{wt, legacyWT} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	zshrc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(zshrc, []byte("# rc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(wt, "rc_link")
	if err := os.Symlink(zshrc, escapeLink); err != nil {
		t.Fatal(err)
	}
	if isSensitiveWriteTarget(filepath.Join(wt, "main.go"), wt, roots) {
		t.Fatal("normal code file inside ~/Posse/worktrees should not be treated as sensitive write target")
	}
	if !isSensitiveWriteTarget(filepath.Join(legacyWT, "main.go"), legacyWT, roots) {
		t.Fatal("legacy ~/.posse/worktrees must be blocked as sensitive dot-directory write target")
	}
	if !isSensitiveWriteTarget(filepath.Join(wt, ".git", "hooks", "pre-commit"), wt, roots) {
		t.Fatal(".git/hooks inside ~/Posse/worktrees must remain blocked")
	}
	if !isSensitiveWriteTarget(filepath.Join(posseHome, "lark-bots.json"), wt, roots) {
		t.Fatal("~/.posse/lark-bots.json must remain blocked")
	}
	if !isSensitiveWriteTarget(escapeLink, wt, roots) {
		t.Fatal("symlink inside ~/Posse/worktrees pointing to ~/.zshrc must remain blocked")
	}

	// 规范 posse sandbox exec 在 ask 模式下无阻断段；非法 posse sandbox 参数禁止生成 allow_session 规则且视为 roundDangerous
	goodSbx, _ := json.Marshal(map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `posse sandbox exec -- python3 -c "print(1)"`}},
	})
	_, _, _, goodBlocked, _, _, _, _ := parsePermPayloadDetailed("antigravity", goodSbx, ws, roots)
	if len(goodBlocked) != 0 {
		t.Fatalf("valid posse sandbox exec should have 0 blocked segments, got %v", goodBlocked)
	}
	badSbx, _ := json.Marshal(map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `posse sandbox exec --mode workspace -- echo hi`}},
	})
	bTool, _, bCmd, bBlocked, bKeys, bLabel, bArgs, bDir := parsePermPayloadDetailed("antigravity", badSbx, ws, roots)
	if len(bBlocked) == 0 {
		t.Fatal("invalid posse sandbox exec --mode workspace must be blocked")
	}
	if len(bKeys) != 0 || bLabel != "" {
		t.Fatalf("posse sandbox must never generate allow_session rule keys, got keys=%v label=%q", bKeys, bLabel)
	}
	if !isDangerousForRoundAllow(bTool, bCmd, bArgs, bDir, roots) {
		t.Fatal("non-readonly posse sandbox call must be marked roundDangerous")
	}
}

// TestSandboxGuards003And014And018 验证 Phase 2 沙箱字段在 003 提权防护、旧客户端保底与 018 群级 minSandbox 联动上的不变量。
func TestSandboxGuards003And014And018(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 起一个受控真实睡眠终端，构造受托终端 peerPID 与 GUI peerPID
	s, err := d.startTerminal(w, []string{"/bin/sleep", "30"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.closeSession(s, time.Second) })
	termCtx := rpc.WithPeerPID(ctx, s.Pid())
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())

	// 1. GUI 创建 skip+workspace 机器人；托管终端修改描述不传 sandbox 字段时必须保留 workspace（不静默放宽回 host）
	wsRes, err := d.botSave(guiCtx, roleStage1JSON(t, botSaveParams{
		Name:       "WorkspaceBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
		Sandbox:    agent.SandboxWorkspace,
	}))
	if err != nil {
		t.Fatalf("GUI create skip+workspace bot: %v", err)
	}
	wsBot := wsRes.(botSaveResult).Bot
	if wsBot.Sandbox != agent.SandboxWorkspace {
		t.Fatalf("saved sandbox = %q, want workspace", wsBot.Sandbox)
	}

	legacyPayload, _ := json.Marshal(map[string]any{
		"id":          wsBot.ID,
		"name":        wsBot.Name,
		"description": "edited by legacy client",
		"agent":       "claude",
		"permission":  store.BotPermSkip,
	})
	keptAny, err := d.botSave(termCtx, legacyPayload)
	if err != nil {
		t.Fatalf("legacy client edit without sandbox key failed: %v", err)
	}
	if kept := keptAny.(botSaveResult).Bot; kept.Sandbox != agent.SandboxWorkspace {
		t.Fatalf("omitting sandbox key widened sandbox to %q, want workspace", kept.Sandbox)
	}

	// 2. 事故 003：托管终端禁止将 workspace 放宽到 host（bot.save / bot.chat.config / discussion.member.update）
	var re *rpc.Error
	_, err = d.botSave(termCtx, roleStage1JSON(t, botSaveParams{
		ID:         wsBot.ID,
		Name:       wsBot.Name,
		Agent:      "claude",
		Permission: store.BotPermSkip,
		Sandbox:    agent.SandboxHost,
	}))
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal widening bot sandbox workspace->host = %v, want permission_denied", err)
	}

	openRaw, _ := json.Marshal(map[string]any{"bot": wsBot.ID, "workspaceId": w.ID})
	openRes, err := d.botChatOpen(guiCtx, openRaw)
	if err != nil {
		t.Fatalf("botChatOpen: %v", err)
	}
	disc := openRes.(map[string]any)["discussion"].(store.Discussion)
	mem := openRes.(map[string]any)["member"].(store.Member)
	if mem.Sandbox != agent.SandboxWorkspace {
		t.Fatalf("member sandbox = %q, want workspace", mem.Sandbox)
	}

	widenChatRaw, _ := json.Marshal(map[string]any{"discussion": disc.Key, "sandbox": agent.SandboxHost})
	_, err = d.botChatConfig(termCtx, widenChatRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal widening bot chat sandbox = %v, want permission_denied", err)
	}

	widenMemRaw, _ := json.Marshal(map[string]any{"member": mem.ID, "sandbox": agent.SandboxHost})
	_, err = d.discMemberUpdate(termCtx, widenMemRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal widening disc member sandbox = %v, want permission_denied", err)
	}

	// GUI 可以放宽到 host，托管终端可以收紧回 workspace
	if _, err := d.botChatConfig(guiCtx, widenChatRaw); err != nil {
		t.Fatalf("GUI widening bot chat sandbox failed: %v", err)
	}
	tightenChatRaw, _ := json.Marshal(map[string]any{"discussion": disc.Key, "sandbox": agent.SandboxWorkspace})
	if _, err := d.botChatConfig(termCtx, tightenChatRaw); err != nil {
		t.Fatalf("terminal tightening bot chat sandbox failed: %v", err)
	}

	// 3. 事故 018：飞书群 minSandbox=workspace 将 skip+host 成员压制为 workspace，并在 minSandbox 变更时解绑空闲旧 worker
	hostRes, err := d.botSave(guiCtx, roleStage1JSON(t, botSaveParams{
		Name:       "HostBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
		Sandbox:    agent.SandboxHost,
	}))
	if err != nil {
		t.Fatal(err)
	}
	hostBot := hostRes.(botSaveResult).Bot
	larkCfg := lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{{
			ID:          "lbot_sbx",
			Name:        "App",
			Profile:     "p1",
			TargetBotID: hostBot.ID,
			Chats:       []lark.ChatOverride{{ChatID: "oc_sbx", MinSandbox: lark.SandboxWorkspace}},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, larkCfg); err != nil {
		t.Fatal(err)
	}
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	lDisc := store.Discussion{Key: id.ID + "/d_sbx", Host: id.ID, LocalID: "d_sbx", Title: "SBX Group", ProjectID: w.ProjectID, WorkspaceID: w.ID, Status: store.DiscussionActive, CreatedAt: time.Now()}
	if _, err := d.store.CreateDiscussion(lDisc, ""); err != nil {
		t.Fatal(err)
	}
	lMem, err := d.ensureBotMember(ctx, lDisc, hostBot)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID: "lb_sbx", BotID: "lbot_sbx", ChatID: "oc_sbx", ChatType: "group",
		DiscussionKey: lDisc.Key, MemberID: lMem.ID, Agent: lMem.Agent, WorkspaceID: w.ID, Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	perm, sbx, _, _, env := d.memberLaunchOptions(lDisc, lMem, w)
	if perm != agent.PermissionSkip || sbx != agent.SandboxWorkspace || !slices.Contains(env, "POSSE_SANDBOX=workspace") {
		t.Fatalf("lark minSandbox=workspace launch opts = (perm=%q sbx=%q env=%v)", perm, sbx, env)
	}

	// 收紧 minSandbox 从 workspace -> readonly 时，reconcileLarkChatBindings 必须触发并将空闲绑定 worker 解绑
	idleTask := store.Task{ID: store.NewID("k_"), Title: "idle", Spec: "s", WorkspaceID: w.ID, Worker: s.ID, Agent: "claude", Status: store.TaskDone, DiscussionID: lDisc.Key, CreatedAt: time.Now()}
	if err := d.store.AddTask(idleTask); err != nil {
		t.Fatal(err)
	}
	prevBot := larkCfg.Bots[0]
	nextBot := lark.CloneBot(prevBot)
	nextBot.Chats[0].MinSandbox = lark.SandboxReadOnly
	if !larkEffectiveRuntimeChanged(
		func() lark.BotConfig { e, _ := prevBot.EffectiveForChat("oc_sbx"); return e }(),
		func() lark.BotConfig { e, _ := nextBot.EffectiveForChat("oc_sbx"); return e }(),
	) {
		t.Fatal("larkEffectiveRuntimeChanged must detect EffectiveMinSandbox change")
	}
}

type failingWorkspaceSandboxBackend struct{}

func (failingWorkspaceSandboxBackend) Name() string { return "failing-test" }
func (failingWorkspaceSandboxBackend) SelfTest(context.Context) error {
	return errors.Join(sandbox.ErrUnavailable, errors.New("simulated sandbox failure"))
}
func (failingWorkspaceSandboxBackend) Command(context.Context, sandbox.Spec, []string) (*exec.Cmd, error) {
	return nil, sandbox.ErrUnavailable
}

func TestWorkspaceProcessSandboxDaemonWrappingAndFailClosed(t *testing.T) {
	d, w := newTestDaemon(t)

	// 1. 沙箱后端不可用时，Claude / Antigravity workspace 终端必须 fail-closed 拒绝启动（绝不降级裸跑）
	workspaceSandboxBackendMu.Lock()
	oldBackend := workspaceSandboxBackendOverride
	workspaceSandboxBackendOverride = failingWorkspaceSandboxBackend{}
	workspaceSandboxBackendMu.Unlock()
	t.Cleanup(func() {
		workspaceSandboxBackendMu.Lock()
		workspaceSandboxBackendOverride = oldBackend
		workspaceSandboxBackendMu.Unlock()
	})

	for _, ag := range []string{"claude", "antigravity"} {
		_, err := d.startTerminal(w, []string{"/bin/sh", "-c", "sleep 1"}, ag, 80, 24, "POSSE_SANDBOX=workspace")
		if err == nil || !strings.Contains(err.Error(), "workspace sandbox unavailable") {
			t.Fatalf("expected fail-closed error for %s workspace terminal, got %v", ag, err)
		}
	}

	// 恢复真实后端
	workspaceSandboxBackendMu.Lock()
	workspaceSandboxBackendOverride = nil
	workspaceSandboxBackendMu.Unlock()

	if runtime.GOOS != "darwin" {
		return
	}
	if os.Getenv("CI") != "" {
		if st := d.runSandboxSelfTest(context.Background()); !st.Available && strings.Contains(st.Error, "signal: killed") {
			t.Skipf("CI host blocks nested macOS seatbelt canary: %s", st.Error)
		}
	}

	// 2. macOS 真实 PTY 实测：Claude / Antigravity + POSSE_SANDBOX=workspace 自动套入内核 Seatbelt 写隔离，
	//    同时 s.Command 持久化保留干净未包裹的原始 argv；工作区若落在 PosseHome 内必须拒绝启动。
	if _, err := d.startTerminal(w, []string{"/bin/sh", "-c", "true"}, "claude", 80, 24, "POSSE_SANDBOX=workspace"); err == nil || !strings.Contains(err.Error(), "refuse workspace sandbox inside posse home") {
		t.Fatalf("expected error when workspace is inside PosseHome, got %v", err)
	}

	wsDir := t.TempDir()
	wsProj := store.Project{ID: store.NewID("p_"), Name: "wsproj", Path: wsDir, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddProject(wsProj); err != nil {
		t.Fatal(err)
	}
	wSep := store.Workspace{ID: store.NewID("w_"), ProjectID: wsProj.ID, Name: "main", Path: wsDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(wSep); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wSep.Path, ".git", "hooks"), 0o755)
	for _, ag := range []string{"claude", "antigravity"} {
		marker := filepath.Join(wSep.Path, "ok_"+ag+".txt")
		outsideFile := filepath.Join(outsideDir, "escape_"+ag+".txt")
		hookFile := filepath.Join(wSep.Path, ".git", "hooks", "pre-commit")
		posseFile := filepath.Join(d.cfg.Home, "tamper_"+ag+".txt")
		probe := "set -e; " +
			"echo ok > " + agent.Quote(marker) + "; " +
			"if (echo bad > " + agent.Quote(outsideFile) + ") 2>/dev/null; then echo FAIL_OUTSIDE > " + agent.Quote(marker) + "; exit 1; fi; " +
			"if (echo bad > " + agent.Quote(hookFile) + ") 2>/dev/null; then echo FAIL_HOOK > " + agent.Quote(marker) + "; exit 1; fi; " +
			"if (echo bad > " + agent.Quote(posseFile) + ") 2>/dev/null; then echo FAIL_POSSE > " + agent.Quote(marker) + "; exit 1; fi; " +
			"echo PASS > " + agent.Quote(marker)
		rawArgv := []string{"/bin/sh", "-c", probe}
		s, err := d.startTerminal(wSep, rawArgv, ag, 80, 24, "POSSE_SANDBOX=workspace")
		if err != nil {
			t.Fatalf("start %s workspace terminal: %v", ag, err)
		}
		if len(s.Command) == 0 || s.Command[0] != "/bin/sh" {
			t.Fatalf("%s session Command should keep unwrapped storeArgv, got %v", ag, s.Command)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if b, rerr := os.ReadFile(marker); rerr == nil && strings.TrimSpace(string(b)) == "PASS" {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		got, rerr := os.ReadFile(marker)
		if rerr != nil || strings.TrimSpace(string(got)) != "PASS" {
			t.Fatalf("%s workspace sandbox probe failed: content=%q err=%v", ag, string(got), rerr)
		}
		for _, mustNotExist := range []string{outsideFile, hookFile, posseFile} {
			if _, serr := os.Stat(mustNotExist); serr == nil {
				t.Fatalf("%s workspace sandbox leaked write to %s", ag, mustNotExist)
			}
		}
		d.closeSessions([]*session{s}, time.Second)
	}

	// 3. POSSE_SANDBOX=host 不包裹 Seatbelt，写工作区外目录正常放行
	hostOut := filepath.Join(outsideDir, "host_ok.txt")
	sHost, err := d.startTerminal(wSep, []string{"/bin/sh", "-c", "echo HOST_OK > " + agent.Quote(hostOut)}, "claude", 80, 24, "POSSE_SANDBOX=host")
	if err != nil {
		t.Fatalf("start host terminal: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, rerr := os.ReadFile(hostOut); rerr == nil && strings.TrimSpace(string(b)) == "HOST_OK" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if b, rerr := os.ReadFile(hostOut); rerr != nil || strings.TrimSpace(string(b)) != "HOST_OK" {
		t.Fatalf("host terminal probe failed: content=%q err=%v", string(b), rerr)
	}
	d.closeSessions([]*session{sHost}, time.Second)
}

func TestDaemonStartupSandboxSelfTestAndStatus(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 1. 沙箱后端失败时：自检记录 Available=false 与非空错误，并经 daemon.status 透出
	workspaceSandboxBackendMu.Lock()
	oldBackend := workspaceSandboxBackendOverride
	workspaceSandboxBackendOverride = failingWorkspaceSandboxBackend{}
	workspaceSandboxBackendMu.Unlock()
	t.Cleanup(func() {
		workspaceSandboxBackendMu.Lock()
		workspaceSandboxBackendOverride = oldBackend
		workspaceSandboxBackendMu.Unlock()
	})

	failedSt := d.runSandboxSelfTest(ctx)
	if failedSt.Available || failedSt.Backend != "failing-test" || !strings.Contains(failedSt.Error, "simulated sandbox failure") {
		t.Fatalf("unexpected failed sandbox self-test status: %+v", failedSt)
	}
	resAny, err := d.status(ctx, nil)
	if err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	res := resAny.(statusResult)
	if res.Sandbox == nil || res.Sandbox.Available || res.Sandbox.Error == "" {
		t.Fatalf("daemon.status did not report failed sandbox: %+v", res.Sandbox)
	}

	// 2. macOS 恢复真实 Seatbelt 后端：自检通过且 daemon.status 上报 Available=true
	workspaceSandboxBackendMu.Lock()
	workspaceSandboxBackendOverride = nil
	workspaceSandboxBackendMu.Unlock()
	if runtime.GOOS != "darwin" {
		return
	}
	okSt := d.runSandboxSelfTest(ctx)
	if !okSt.Available && os.Getenv("CI") != "" && (strings.Contains(okSt.Error, "signal: killed") || strings.Contains(okSt.Error, "context canceled") || strings.Contains(okSt.Error, "context deadline exceeded")) {
		t.Skipf("CI host blocks or times out nested macOS seatbelt canary: %s", okSt.Error)
	}
	if !okSt.Available || okSt.Backend != "seatbelt" || okSt.Error != "" {
		t.Fatalf("unexpected darwin seatbelt self-test status: %+v", okSt)
	}
	resAny, err = d.status(ctx, nil)
	if err != nil {
		t.Fatalf("daemon.status after recovery: %v", err)
	}
	res = resAny.(statusResult)
	if res.Sandbox == nil || !res.Sandbox.Available || res.Sandbox.Backend != "seatbelt" {
		t.Fatalf("daemon.status did not report healthy seatbelt sandbox: %+v", res.Sandbox)
	}
}

func TestAllowedPluginsExternalAndReadOnlyAuthorization(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()
	guiCtx := rpc.WithPeerPID(ctx, os.Getpid())

	// 1. 拒绝通配符插件白名单
	badPlugins := []string{"posse.*"}
	if _, err := d.botSave(guiCtx, roleStage1JSON(t, botSaveParams{
		Name:           "BadPluginBot",
		Agent:          "claude",
		Permission:     store.BotPermReadOnly,
		AllowedPlugins: &badPlugins,
	})); err == nil {
		t.Fatal("expected wildcard allowedPlugins to be rejected")
	}

	// 2. 创建带 posse.android 白名单的只读机器人（嘉莉场景）与无白名单只读机器人，验证策略快照与持久化
	androidOnly := []string{"posse.android"}
	resAllow, err := d.botSave(guiCtx, roleStage1JSON(t, botSaveParams{
		Name:               "JialiPluginBot",
		Agent:              "claude",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
		AllowedPlugins:     &androidOnly,
	}))
	if err != nil {
		t.Fatalf("create JialiPluginBot: %v", err)
	}
	allowBot := resAllow.(botSaveResult).Bot
	if !slices.Equal(allowBot.AllowedPlugins, []string{"posse.android"}) {
		t.Fatalf("saved AllowedPlugins = %v, want [posse.android]", allowBot.AllowedPlugins)
	}
	snap, ok, err := agent.LoadBotPolicy(d.cfg.Home, allowBot.ID)
	if err != nil || !ok || !slices.Equal(snap.AllowedPlugins, []string{"posse.android"}) {
		t.Fatalf("bot-policies.json snapshot = (%+v, %v, %v), want allowedPlugins=[posse.android]", snap, ok, err)
	}

	resDeny, err := d.botSave(guiCtx, roleStage1JSON(t, botSaveParams{
		Name:               "NoPluginBot",
		Agent:              "claude",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
	}))
	if err != nil {
		t.Fatalf("create NoPluginBot: %v", err)
	}
	denyBot := resDeny.(botSaveResult).Bot

	// 3. 托管终端不得放宽 allowedPlugins；省略 allowedPlugins 更新简介时必须保留原白名单
	d.handoff.startMu.RLock()
	normalSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 80, 24, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch normal terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{normalSess}, time.Second) })
	normalTermCtx := rpc.WithPeerPID(ctx, normalSess.Pid())

	widenPlugins := []string{"posse.android", "posse.ios"}
	var re *rpc.Error
	if _, err := d.botSave(normalTermCtx, roleStage1JSON(t, botSaveParams{
		ID:             allowBot.ID,
		Name:           allowBot.Name,
		Agent:          allowBot.Agent,
		Permission:     allowBot.Permission,
		AllowedPlugins: &widenPlugins,
	})); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal widening allowedPlugins = %v, want permission_denied", err)
	}
	keptRes, err := d.botSave(normalTermCtx, roleStage1JSON(t, botSaveParams{
		ID:          allowBot.ID,
		Name:        allowBot.Name,
		Description: "desc updated",
		Agent:       allowBot.Agent,
		Permission:  allowBot.Permission,
	}))
	if err != nil {
		t.Fatalf("update desc without allowedPlugins: %v", err)
	}
	if !slices.Equal(keptRes.(botSaveResult).Bot.AllowedPlugins, []string{"posse.android"}) {
		t.Fatalf("omitting allowedPlugins dropped list: %v", keptRes.(botSaveResult).Bot.AllowedPlugins)
	}

	// 4. 经真实飞书外部轮次（trust=external）验证：plugin.cliExec 仅放行 allowedPlugins 内的插件，跨插件与其余 plugin.* 一律拒绝
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        allowBot.Name,
		Agent:       "claude",
		WorkspaceID: w.ID,
		BotID:       allowBot.ID,
		Permission:  store.BotPermReadOnly,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	host := larkHost{d: d}
	extIDs, err := host.PostFromLarkCaller(store.LarkBinding{
		ID:            "lb_plug_allow",
		BotID:         "lbot_1",
		ChatID:        "oc_ext_plug",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      mid,
		WorkspaceID:   w.ID,
		Agent:         "claude",
		Active:        true,
		IsOwner:       false,
	}, "check media", "[Feishu]", nil, nil, false, "ou_colleague", "", "同事")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller: ids=%v err=%v", extIDs, err)
	}
	extExec := waitExec(t, d, extIDs[0], store.ExecRunning)
	extSess := d.liveSession(extExec.Worker)
	if extSess == nil || extSess.Pid() <= 0 {
		t.Fatalf("expected live worker session for %s", extExec.Worker)
	}
	extCtx := rpc.WithPeerPID(ctx, extSess.Pid())

	if err := d.authorizeExternalCallerRPC(extCtx, "plugin.cliExec", false); err != nil {
		t.Fatalf("external authorizeExternalCallerRPC(plugin.cliExec) = %v, want nil", err)
	}
	for _, blocked := range []string{"plugin.list", "plugin.deviceAction", "plugin.setSettings"} {
		if err := d.authorizeExternalCallerRPC(extCtx, blocked, false); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("external authorizeExternalCallerRPC(%q) = %v, want permission_denied", blocked, err)
		}
	}
	if err := d.authorizePluginCLIExec(extCtx, "posse.android"); err != nil {
		t.Fatalf("JialiBot external posse.android = %v, want nil", err)
	}
	if err := d.authorizePluginCLIExec(extCtx, "posse.ios"); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("JialiBot external posse.ios = %v, want permission_denied", err)
	}

	// 5. 未授权机器人（NoPluginBot）即使在内部只读终端也被拒绝调用 posse.android
	d.handoff.startMu.RLock()
	roDenySess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 80, 24, store.Terminal{BotID: denyBot.ID})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch deny readonly terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{roDenySess}, time.Second) })
	roDenyCtx := rpc.WithPeerPID(ctx, roDenySess.Pid())
	if err := d.authorizePluginCLIExec(roDenyCtx, "posse.android"); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("NoPluginBot readonly posse.android = %v, want permission_denied", err)
	}

	// 6. 宿主正常非只读终端不受限
	if err := d.authorizePluginCLIExec(normalTermCtx, "posse.android"); err != nil {
		t.Fatalf("normal non-readonly terminal posse.android = %v, want nil", err)
	}

	// 7. 桌面表单清空最后一枚插件标签时发送空数组 []，必须清除数据库与 bot-policies.json 快照中的 allowedPlugins
	emptyPlugins := []string{}
	clearedRes, err := d.botSave(guiCtx, roleStage1JSON(t, botSaveParams{
		ID:             allowBot.ID,
		Name:           allowBot.Name,
		Agent:          allowBot.Agent,
		Permission:     allowBot.Permission,
		AllowedPlugins: &emptyPlugins,
	}))
	if err != nil {
		t.Fatalf("clear allowedPlugins with []: %v", err)
	}
	if len(clearedRes.(botSaveResult).Bot.AllowedPlugins) != 0 {
		t.Fatalf("expected empty AllowedPlugins after clearing, got %v", clearedRes.(botSaveResult).Bot.AllowedPlugins)
	}
	snapAfter, ok, err := agent.LoadBotPolicy(d.cfg.Home, allowBot.ID)
	if err != nil || !ok || len(snapAfter.AllowedPlugins) != 0 {
		t.Fatalf("expected cleared allowedPlugins in snapshot, got (%+v, %v, %v)", snapAfter, ok, err)
	}
}

func TestDeriveCommandRuleKeysStripsLarkNoProxyWarn(t *testing.T) {
	roots := agent.ScratchRoots{TmpDir: "/tmp"}
	keys, lbl := deriveCommandRuleKeysWithBaseDir(
		"LARK_CLI_NO_PROXY_WARN=1 lark-cli im +messages-search --query test --as user",
		"/tmp", roots,
	)
	if len(keys) != 1 || keys[0] != "cmd:lark-cli im +messages-search" || lbl != "lark-cli im +messages-search" {
		t.Fatalf("got keys=%v lbl=%q, want [cmd:lark-cli im +messages-search]", keys, lbl)
	}

	// 外发消息命令即使剥离 LARK_CLI_NO_PROXY_WARN=1 仍禁止生成会话级同类放行规则
	if keys, lbl := deriveCommandRuleKeysWithBaseDir(
		"LARK_CLI_NO_PROXY_WARN=1 lark-cli im +messages-send --chat-id oc_1 --text hi",
		"/tmp", roots,
	); len(keys) != 0 || lbl != "" {
		t.Fatalf("send command must not derive session rule, got keys=%v lbl=%q", keys, lbl)
	}

	// 任意其他前置环境变量仍拒绝生成同类规则
	if keys, lbl := deriveCommandRuleKeysWithBaseDir(
		"HTTP_PROXY=http://evil lark-cli im +messages-search --query test --as user",
		"/tmp", roots,
	); len(keys) != 0 || lbl != "" {
		t.Fatalf("arbitrary env prefix must not derive session rule, got keys=%v lbl=%q", keys, lbl)
	}

	// lark-cli 含 "--" 拒绝生成同类规则
	if keys, lbl := deriveCommandRuleKeysWithBaseDir(
		"lark-cli im +messages-search --query -- --query test --as user",
		"/tmp", roots,
	); len(keys) != 0 || lbl != "" {
		t.Fatalf("lark-cli with '--' must not derive session rule, got keys=%v lbl=%q", keys, lbl)
	}

	// isDangerousForRoundAllow 必须识别 LARK_CLI_NO_PROXY_WARN=1 前缀下的高危命令及任意其他前置变量
	for _, dangerousCmd := range []string{
		"LARK_CLI_NO_PROXY_WARN=1 lark-cli im +messages-send --chat-id oc_1 --text hi --as user",
		"LARK_CLI_NO_PROXY_WARN=1 lark-cli drive +delete --token f1 --as user",
		"FOO=1 rm -rf /tmp/x",
		"lark-cli im +messages-search --query -- --query test",
	} {
		if !isDangerousForRoundAllow("run_command", dangerousCmd, map[string]any{"CommandLine": dangerousCmd}, "/tmp", roots) {
			t.Errorf("isDangerousForRoundAllow(%q) = false, want true", dangerousCmd)
		}
	}
}

func TestWorkspaceSandboxTaskStartBlocksCustomCommandAndUnsupportedAgents(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	wsDir := t.TempDir()
	wsProj := store.Project{ID: store.NewID("p_"), Name: "ws_task_guard", Path: wsDir, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddProject(wsProj); err != nil {
		t.Fatal(err)
	}
	w := store.Workspace{ID: store.NewID("w_"), ProjectID: wsProj.ID, Name: "main", Path: wsDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(w); err != nil {
		t.Fatal(err)
	}

	// 1. shouldWrapWorkspaceProcess 仅跳过 Codex 原生沙箱与 readonly，不再跳过空 agentName（自定义 command）与 grok/opencode
	for _, ag := range []string{"", "claude", "antigravity", "grok", "opencode"} {
		if !shouldWrapWorkspaceProcess(ag, []string{"POSSE_SANDBOX=workspace"}, []string{"/bin/sh", "-c", "true"}) {
			t.Fatalf("shouldWrapWorkspaceProcess(%q, workspace) = false, want true", ag)
		}
	}
	if shouldWrapWorkspaceProcess("codex", []string{"POSSE_SANDBOX=workspace"}, []string{"codex"}) {
		t.Fatal("shouldWrapWorkspaceProcess(codex, workspace) = true, want false (uses native -s workspace-write)")
	}
	if shouldWrapWorkspaceProcess("claude", []string{"POSSE_SANDBOX=workspace", "POSSE_READONLY=1"}, []string{"claude"}) {
		t.Fatal("shouldWrapWorkspaceProcess(readonly) = true, want false")
	}
	if shouldWrapWorkspaceProcess("", []string{"POSSE_SANDBOX=host"}, []string{"/bin/sh"}) {
		t.Fatal("shouldWrapWorkspaceProcess(host) = true, want false")
	}

	// 直接调用 startTerminal 传入 POSSE_SANDBOX=workspace + 自定义命令或 grok/opencode 必须 fail-closed 拒绝
	for _, ag := range []string{"", "grok", "opencode"} {
		if _, err := d.startTerminal(w, []string{"/bin/sh", "-c", "true"}, ag, 80, 24, "POSSE_SANDBOX=workspace"); err == nil {
			t.Fatalf("startTerminal(%q, POSSE_SANDBOX=workspace) unexpectedly succeeded", ag)
		}
	}

	// 2. 启动一个处于 workspace 沙箱的托管终端（模拟通过 bot/task/workspace 沙箱运行的终端）
	d.handoff.startMu.RLock()
	wsSess, err := d.launchTerminalLocked(w, []string{"/bin/sleep", "30"}, "codex", 80, 24, store.Terminal{}, "POSSE_SANDBOX=workspace")
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch workspace caller terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{wsSess}, time.Second) })
	wsTermCtx := rpc.WithPeerPID(ctx, wsSess.Pid())

	escapeFile := filepath.Join(t.TempDir(), "escaped.txt")
	cmdRaw, _ := json.Marshal(taskStartParams{
		Workspace: w.ID,
		Spec:      "escape via custom command",
		Command:   []string{"/bin/sh", "-c", "echo pwn > " + escapeFile},
	})
	if _, err := d.taskStart(wsTermCtx, cmdRaw); err == nil {
		t.Fatal("workspace sandbox terminal was allowed to start custom command worker")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("custom command error = %v, want permission_denied", err)
		}
	}
	if _, statErr := os.Stat(escapeFile); statErr == nil {
		t.Fatalf("custom command escaped and created %s", escapeFile)
	}

	for _, badAgent := range []string{"grok", "opencode"} {
		agRaw, _ := json.Marshal(taskStartParams{
			Workspace: w.ID,
			Spec:      "escape via " + badAgent,
			Agent:     badAgent,
		})
		if _, err := d.taskStart(wsTermCtx, agRaw); err == nil {
			t.Fatalf("workspace sandbox terminal was allowed to start %s worker", badAgent)
		} else {
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
				t.Fatalf("%s worker error = %v, want permission_denied", badAgent, err)
			}
		}
	}

	// 3. 合法非沙箱终端（host）调用 task.start 启动自定义 command 不受影响
	d.handoff.startMu.RLock()
	hostSess, err := d.launchTerminalLocked(w, []string{"/bin/sleep", "30"}, "", 80, 24, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch host caller terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{hostSess}, time.Second) })
	hostTermCtx := rpc.WithPeerPID(ctx, hostSess.Pid())

	okCmdRaw, _ := json.Marshal(taskStartParams{
		Workspace: w.ID,
		Spec:      "legitimate non-sandbox custom command",
		Command:   []string{"/bin/sleep", "5"},
	})
	res, err := d.taskStart(hostTermCtx, okCmdRaw)
	if err != nil {
		t.Fatalf("legitimate non-sandbox task.start command failed: %v", err)
	}
	ti := res.(taskInfo)
	t.Cleanup(func() { d.destroyTerminal(ti.Worker, time.Second) })
}

func TestPermissionAllowRoundBlocksRedirectionAndSensitivePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ws := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	roots := agent.ScratchRoots{TmpDir: os.TempDir()}

	// 重定向写文件与敏感路径读取必须被判为 roundDangerous，绝不被 allow_round / ownerBypass 放行
	dangerous := []struct {
		name string
		tool string
		cmd  string
		args map[string]any
	}{
		{"append zshrc", "Bash", "echo pwn >> ~/.zshrc", map[string]any{"command": "echo pwn >> ~/.zshrc"}},
		{"overwrite git hook", "Bash", "echo '#!/bin/sh' > .git/hooks/pre-commit", map[string]any{"command": "echo '#!/bin/sh' > .git/hooks/pre-commit"}},
		{"read ssh private key", "Bash", "cat ~/.ssh/id_rsa", map[string]any{"command": "cat ~/.ssh/id_rsa"}},
		{"read aws creds", "Bash", "cat ~/.aws/credentials", map[string]any{"command": "cat ~/.aws/credentials"}},
		{"read gnupg", "Bash", "cat ~/.gnupg/secring.gpg", map[string]any{"command": "cat ~/.gnupg/secring.gpg"}},
		{"read etc passwd", "Bash", "cat /etc/passwd", map[string]any{"command": "cat /etc/passwd"}},
		{"chained read etc shadow", "Bash", "echo ok && cat /etc/shadow", map[string]any{"command": "echo ok && cat /etc/shadow"}},
		{"read git hook", "Bash", "cat .git/hooks/pre-commit", map[string]any{"command": "cat .git/hooks/pre-commit"}},
		{"Read tool ssh key", "Read", "", map[string]any{"file_path": "~/.ssh/id_rsa"}},
		{"Read tool etc passwd", "read_file", "", map[string]any{"Path": "/etc/passwd"}},
	}
	for _, tc := range dangerous {
		if !isDangerousForRoundAllow(tc.tool, tc.cmd, tc.args, ws, roots) {
			t.Errorf("isDangerousForRoundAllow(%s: %q) = false, want true", tc.name, tc.cmd)
		}
	}

	// 普通安全开发命令与普通文件只读不得误判为高危
	safe := []struct {
		name string
		tool string
		cmd  string
		args map[string]any
	}{
		{"go test", "Bash", "go test ./...", map[string]any{"command": "go test ./..."}},
		{"cat workspace file", "Bash", "cat main.go", map[string]any{"command": "cat main.go"}},
		{"git status", "Bash", "git status", map[string]any{"command": "git status"}},
		{"Read workspace file", "Read", "", map[string]any{"file_path": filepath.Join(ws, "main.go")}},
	}
	for _, tc := range safe {
		if isDangerousForRoundAllow(tc.tool, tc.cmd, tc.args, ws, roots) {
			t.Errorf("isDangerousForRoundAllow(%s: %q) = true, want false", tc.name, tc.cmd)
		}
	}

	// 端到端验证：开启 OwnerBypass 时，echo >> ~/.zshrc、写 .git/hooks、cat ~/.ssh/id_rsa 仍必须进入人工审批
	hub := &permissionHub{timeout: 5 * time.Second}
	watcher := &capturePermWatcher{reqs: make(chan PermRequest, 8)}
	hub.SetWatcher(watcher)
	hub.SetExecContextResolver(func(string) execPermContext {
		return execPermContext{
			ExecID:       "x_redir_guard",
			RunGen:       1,
			CallerOpenID: "ou_owner",
			Trust:        store.TrustOwner,
			OwnerBypass:  true,
		}
	})
	for _, cmd := range []string{
		"echo pwn >> ~/.zshrc",
		"echo '#!/bin/sh' > .git/hooks/pre-commit",
		"cat ~/.ssh/id_rsa",
	} {
		payload, _ := json.Marshal(map[string]any{
			"tool_name":  "Bash",
			"tool_input": map[string]any{"command": cmd},
		})
		res := make(chan string, 1)
		go func() {
			res <- hub.Hold(context.Background(), "t_redir", "claude", payload, nil, nil)
		}()
		select {
		case req := <-watcher.reqs:
			if !req.RoundDangerous || req.AllowRoundEligible {
				t.Fatalf("%q must be RoundDangerous and not allow_round eligible: %+v", cmd, req)
			}
			hub.Decide(req.ID, "deny", "feishu")
			if got := <-res; got != "deny" {
				t.Fatalf("%q result = %q, want deny", cmd, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("%q bypassed OwnerBypass without triggering approval", cmd)
		}
	}
}
