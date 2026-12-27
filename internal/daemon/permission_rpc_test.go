package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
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
	_, err = d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		Name:       "SkipBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal creating skip bot = %v, want permission_denied", err)
	}

	// 2. 终端子进程可创建 ask 机器人，但禁止将其提权到 skip
	askRes, err := d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		Name:       "AskBot",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatalf("terminal creating ask bot: %v", err)
	}
	askBot := askRes.(roleSaveResult).Bot

	_, err = d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		ID:         askBot.ID,
		Name:       askBot.Name,
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal escalating ask->skip = %v, want permission_denied", err)
	}

	// 3. 人工/GUI 可创建 skip 机器人；此后终端子进程修改其描述（保持 skip）或降权到 ask 均允许
	skipRes, err := d.roleSave(guiCtx, roleStage1JSON(t, roleSaveParams{
		Name:       "HumanSkipBot",
		Agent:      "claude",
		Permission: store.BotPermSkip,
	}))
	if err != nil {
		t.Fatalf("GUI creating skip bot: %v", err)
	}
	skipBot := skipRes.(roleSaveResult).Bot

	if _, err := d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		ID:          skipBot.ID,
		Name:        skipBot.Name,
		Description: "updated by agent",
		Agent:       "claude",
		Permission:  store.BotPermSkip,
	})); err != nil {
		t.Fatalf("terminal editing non-permission field on existing skip bot failed: %v", err)
	}
	if _, err := d.roleSave(termCtx, roleStage1JSON(t, roleSaveParams{
		ID:         skipBot.ID,
		Name:       skipBot.Name,
		Agent:      "claude",
		Permission: store.BotPermAsk,
	})); err != nil {
		t.Fatalf("terminal downgrading skip->ask failed: %v", err)
	}

	// 4. bot.chat.config：终端子进程禁止将 ask 机器人直聊提权到 skip，GUI 允许
	openRaw, _ := json.Marshal(map[string]any{"role": askBot.ID, "workspaceId": w.ID})
	openRes, err := d.roleChatOpen(guiCtx, openRaw)
	if err != nil {
		t.Fatalf("roleChatOpen: %v", err)
	}
	discKey := openRes.(map[string]any)["discussion"].(store.Discussion).Key

	escRaw, _ := json.Marshal(map[string]any{"discussion": discKey, "permission": store.BotPermSkip})
	_, err = d.roleChatConfig(termCtx, escRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("terminal escalating bot chat to skip = %v, want permission_denied", err)
	}
	if _, err := d.roleChatConfig(guiCtx, escRaw); err != nil {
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
	_, err = d.rolePresets(termCtx, presetRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("rolePresets(skip) from terminal peer = %v, want permission_denied", err)
	}

	// 2. discussion.member.add 禁止托管终端添加 permission=skip 成员
	addSkipRaw, _ := json.Marshal(map[string]any{
		"discussion": disc.Key,
		"name":       "EscSkip",
		"agent":      "claude",
		"workspace":  w.ID,
		"permission": store.BotPermSkip,
	})
	_, err = d.discMemberAdd(termCtx, addSkipRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("discMemberAdd(skip) from terminal peer = %v, want permission_denied", err)
	}

	// 3. GUI 添加 ask 成员后，托管终端禁止通过 discussion.member.update 提权到 skip
	addAskRaw, _ := json.Marshal(map[string]any{
		"discussion": disc.Key,
		"name":       "AskMem",
		"agent":      "claude",
		"workspace":  w.ID,
		"permission": store.BotPermAsk,
	})
	added, err := d.discMemberAdd(guiCtx, addAskRaw)
	if err != nil {
		t.Fatalf("gui discMemberAdd(ask): %v", err)
	}
	mem := added.(store.Member)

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

	// Posse 托管 worktrees 目录下的普通代码文件写入不被误判为敏感点目录写入，但 .git/hooks 与软链逃逸仍拦截
	wt := filepath.Join(posseHome, "worktrees", "proj", "feat")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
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
		t.Fatal("normal code file inside ~/.posse/worktrees should not be treated as sensitive write target")
	}
	if !isSensitiveWriteTarget(filepath.Join(wt, ".git", "hooks", "pre-commit"), wt, roots) {
		t.Fatal(".git/hooks inside ~/.posse/worktrees must remain blocked")
	}
	if !isSensitiveWriteTarget(filepath.Join(posseHome, "lark-bots.json"), wt, roots) {
		t.Fatal("~/.posse/lark-bots.json must remain blocked")
	}
	if !isSensitiveWriteTarget(escapeLink, wt, roots) {
		t.Fatal("symlink inside ~/.posse/worktrees pointing to ~/.zshrc must remain blocked")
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
