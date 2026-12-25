package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestExternalCallerRPCPeerPIDHardBlockAndCrossDiscReadDeny(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	otherDisc := call(t, d.discCreate, map[string]any{"title": "PrivateOwnerDisc", "workspace": w.ID}).(store.Discussion)
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}

	roRole, err := d.store.SaveBot(store.Bot{Name: "ExtRO", Agent: "claude", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        roRole.Name,
		Agent:       "claude",
		WorkspaceID: w.ID,
		BotID:       roRole.ID,
		Permission:  store.BotPermReadOnly,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	host := larkHost{d: d}
	b := store.LarkBinding{
		ID:            "lb_rpc_iso",
		BotID:         "lbot_1",
		ChatID:        "oc_ext",
		ChatType:      "p2p",
		DiscussionKey: disc.Key,
		MemberID:      mid,
		WorkspaceID:   w.ID,
		Agent:         "claude",
		Active:        true,
		IsOwner:       false,
	}
	extIDs, err := host.PostFromLarkCaller(b, "check info", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller: ids=%v err=%v", extIDs, err)
	}
	extExec := waitExec(t, d, extIDs[0], store.ExecRunning)
	sess := d.liveSession(extExec.Worker)
	if sess == nil || sess.Pid() <= 0 {
		t.Fatalf("expected live worker session for %s", extExec.Worker)
	}

	// 仅带内核 peerPID（模拟子进程清掉全部 POSSE_* 环境变量、不传 caller）
	extCtx := rpc.WithPeerPID(context.Background(), sess.Pid())

	deniedMethods := []string{
		"history.search",
		"history.show",
		"history.list",
		"project.list",
		"workspace.list",
		"lark.bots.list",
		"discussion.list",
		"discussion.search",
		"terminal.list",
		"bot.memory.set",
		"permission.decide",
	}
	for _, m := range deniedMethods {
		err := d.authorizeExternalCallerRPC(extCtx, m, false)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Errorf("external peer calling %q = %v, want permission_denied", m, err)
		}
	}
	if err := d.authorizeExternalCallerRPC(extCtx, "terminal.attach", true); err == nil {
		t.Fatal("external peer must not access stream RPC")
	}

	allowedMethods := []string{
		"hook.event",
		"hook.permission.hold",
		"discussion.read",
		"discussion.ack",
		"task.done",
		"task.show",
		"bot.get",
	}
	for _, m := range allowedMethods {
		if err := d.authorizeExternalCallerRPC(extCtx, m, false); err != nil {
			t.Errorf("external peer calling allowed method %q failed: %v", m, err)
		}
	}

	// 跨讨论读取：即使 caller 为空，discReadRange 也必须通过 peerPID 识别并拒绝读取其他讨论
	crossRaw, _ := json.Marshal(discReadParams{Discussion: otherDisc.Key, From: 1, To: 10})
	_, err = d.discRead(extCtx, crossRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("external peer cross-discussion discRead without caller = %v, want permission_denied", err)
	}
}

func TestExternalDMValidationQuotaAndImmediateRevoke(t *testing.T) {
	d, w1, disc := newDiscDaemon(t)
	// 创建独立目录的第二个工作区给外部单聊使用
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "README.md"), []byte("ext"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2 := store.Project{ID: store.NewID("p_"), Name: "ExtProj", Path: dir2, CreatedAt: time.Now()}
	if err := d.store.AddProject(p2); err != nil {
		t.Fatal(err)
	}
	w2 := store.Workspace{ID: store.NewID("w_"), ProjectID: p2.ID, Name: "main", Path: dir2, CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(w2); err != nil {
		t.Fatal(err)
	}

	ownerRole, _ := d.store.SaveBot(store.Bot{Name: "OwnerKeke", Agent: "antigravity", Permission: store.BotPermSkip, DefaultWorkspaceID: w1.ID})
	grokRole, _ := d.store.SaveBot(store.Bot{Name: "ExtGrok", Agent: "grok", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w2.ID})
	extRole, _ := d.store.SaveBot(store.Bot{Name: "ExtClaude", Agent: "claude", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w2.ID})

	// 1. 校验：禁止 externalDm 使用 grok 角色或与 ownerDm 共用工作区/角色
	badGrok := lark.BotConfig{
		ID: "lbot_v", Profile: "p1", OwnerDM: &lark.OwnerDMConfig{TargetBotID: ownerRole.ID, WorkspaceID: w1.ID},
		ExternalDM: &lark.ExternalDMConfig{
			Policy: lark.ExternalDMAllowlist, AllowedUsers: []string{"ou_colleague"},
			TargetBotID: grokRole.ID, WorkspaceID: w2.ID, MaxPermission: lark.PermReadOnly,
		},
	}
	if err := d.validateEffectiveLarkBot(badGrok); err == nil {
		t.Fatal("expected validateEffectiveLarkBot to reject grok role in externalDm")
	}

	badSameWS := badGrok
	badSameWS.ExternalDM = &lark.ExternalDMConfig{
		Policy: lark.ExternalDMAllowlist, AllowedUsers: []string{"ou_colleague"},
		TargetBotID: extRole.ID, WorkspaceID: w1.ID, MaxPermission: lark.PermReadOnly,
	}
	if err := d.validateEffectiveLarkBot(badSameWS); err == nil {
		t.Fatal("expected validateEffectiveLarkBot to reject same workspace as ownerDm")
	}

	// 2. 合法 externalDm 配置保存通过
	validBot := lark.BotConfig{
		ID: "lbot_ext", Name: "Keke", Profile: "p1", Enabled: true,
		OwnerDM: &lark.OwnerDMConfig{TargetBotID: ownerRole.ID, WorkspaceID: w1.ID},
		ExternalDM: &lark.ExternalDMConfig{
			Policy: lark.ExternalDMAllowlist, AllowedUsers: []string{"ou_colleague"},
			TargetBotID: extRole.ID, WorkspaceID: w2.ID, MaxPermission: lark.PermReadOnly,
			MaxConcurrent: 1, RateLimitPerHour: 2,
		},
	}
	saveReq, _ := json.Marshal(map[string]any{"ownerOpenId": "ou_owner", "bot": validBot})
	if _, err := d.larkBotSave(context.Background(), saveReq); err != nil {
		t.Fatalf("larkBotSave valid externalDm failed: %v", err)
	}

	// 3. 持久化频次限流校验（每小时最多 2 次）
	host := larkHost{d: d}
	if err := host.CheckAndRecordExternalQuota("lbot_ext", "ou_colleague", 5, 2); err != nil {
		t.Fatalf("quota 1 failed: %v", err)
	}
	if err := host.CheckAndRecordExternalQuota("lbot_ext", "ou_colleague", 5, 2); err != nil {
		t.Fatalf("quota 2 failed: %v", err)
	}
	if err := host.CheckAndRecordExternalQuota("lbot_ext", "ou_colleague", 5, 2); err == nil {
		t.Fatal("expected 3rd call to hit hourly rate limit")
	}

	// 4. 同事正在执行时，将其从 externalDm.allowedUsers 移除：在途轮次立刻停止、挂起审批立刻取消、p2p 绑定停用
	id, _ := d.identity()
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID: store.NewID("mb_"), Discussion: disc.Key, Name: extRole.Name,
		Agent: "claude", WorkspaceID: w2.ID, BotID: extRole.ID, Permission: store.BotPermReadOnly,
		Owner: id.ID, CreatedAt: time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	b := store.LarkBinding{
		ID: "lb_ext_live", BotID: "lbot_ext", ChatID: "oc_colleague_dm", ChatType: "p2p",
		DiscussionKey: disc.Key, MemberID: mid, WorkspaceID: w2.ID, Agent: "claude",
		Active: true, IsOwner: false,
	}
	if err := d.store.SaveLarkBinding(b); err != nil {
		t.Fatal(err)
	}
	ids, err := host.PostFromLarkCaller(b, "run task", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(ids) != 1 {
		t.Fatalf("PostFromLarkCaller: %v %v", ids, err)
	}
	running := waitExec(t, d, ids[0], store.ExecRunning)

	// 并发上限=1 时再发起应被拦截
	if err := host.CheckAndRecordExternalQuota("lbot_ext", "ou_other", 1, 10); err == nil {
		t.Fatal("expected concurrency limit=1 to reject while 1 external execution is active")
	}

	// 从白名单移除 ou_colleague 并保存配置
	revokedBot := validBot
	revokedBot.ExternalDM = &lark.ExternalDMConfig{
		Policy: lark.ExternalDMAllowlist, AllowedUsers: []string{"ou_other"},
		TargetBotID: extRole.ID, WorkspaceID: w2.ID, MaxPermission: lark.PermReadOnly,
		MaxConcurrent: 1, RateLimitPerHour: 2,
	}
	revokeReq, _ := json.Marshal(map[string]any{"bot": revokedBot})
	if _, err := d.larkBotSave(context.Background(), revokeReq); err != nil {
		t.Fatalf("larkBotSave revoke failed: %v", err)
	}

	afterExec, err := d.store.Execution(running.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterExec.State != store.ExecStopped {
		t.Fatalf("revoked caller active execution state = %q, want stopped", afterExec.State)
	}
	if _, err := d.store.ActiveLarkBinding("lbot_ext", "oc_colleague_dm"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoked caller p2p binding should be deactivated, err=%v", err)
	}
}

func TestExternalSubtaskTrustInheritanceRPCBoundariesAndWorkspaceByNameValidation(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	ownerRole, _ := d.store.SaveBot(store.Bot{Name: "OwnerPrivate", Agent: "claude", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID})
	coordRole, _ := d.store.SaveBot(store.Bot{Name: "CoordAsk", Agent: "claude", Permission: store.BotPermAsk, DefaultWorkspaceID: w.ID})
	subRole, _ := d.store.SaveBot(store.Bot{Name: "SubRO", Agent: "claude", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	if _, _, err := d.writeRoleMemory(ownerRole.ID, "TOP SECRET OWNER MEMORY"); err != nil {
		t.Fatal(err)
	}

	// P1-2: externalDm.workspaceId 按工作区名称传入且与 ownerDm（继承自 ownerRole.DefaultWorkspaceID）指向同目录时必须被拒
	proj, _ := d.store.FindProject(w.ProjectID)
	wsByNameBot := lark.BotConfig{
		ID:      "lbot_wsname",
		Profile: "p1",
		OwnerDM: &lark.OwnerDMConfig{TargetBotID: ownerRole.ID}, // 留空 WorkspaceID，继承 ownerRole.DefaultWorkspaceID
		ExternalDM: &lark.ExternalDMConfig{
			Policy:        lark.ExternalDMAllowlist,
			AllowedUsers:  []string{"ou_colleague"},
			TargetBotID:   subRole.ID,
			WorkspaceID:   proj.Name + "/" + w.Name, // 传名称指向同一目录
			MaxPermission: lark.PermReadOnly,
		},
	}
	if err := d.validateEffectiveLarkBot(wsByNameBot); err == nil {
		t.Fatal("expected validateEffectiveLarkBot to reject externalDm workspace passed by name pointing to ownerDm workspace")
	}

	// 启动一条外部触发的协调者轮次
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID: store.NewID("mb_"), Discussion: disc.Key, Name: coordRole.Name,
		Agent: "claude", WorkspaceID: w.ID, BotID: coordRole.ID,
		Permission: store.BotPermAsk, Owner: id.ID, CreatedAt: time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	b := store.LarkBinding{
		ID: "lb_sub_trust", BotID: "lbot_grp", ChatID: "oc_grp", ChatType: "group",
		DiscussionKey: disc.Key, MemberID: mid, WorkspaceID: w.ID, Agent: "claude", Active: true,
	}
	_ = d.store.SaveLarkBinding(b)
	host := larkHost{d: d}
	ids, err := host.PostFromLarkCaller(b, "investigate bug", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(ids) != 1 {
		t.Fatalf("PostFromLarkCaller: %v %v", ids, err)
	}
	extExec := waitExec(t, d, ids[0], store.ExecRunning)

	// 准备一条主人自己的后台任务用于测试越权窥探
	ownerTask := store.Task{
		ID: "k_owner_secret", WorkspaceID: w.ID, Agent: "claude",
		Title: "Owner Secret Task", Spec: "secret", Worker: "t_owner_only",
		Status: store.TaskRunning, CreatedAt: time.Now(),
	}
	if err := d.store.AddTask(ownerTask); err != nil {
		t.Fatal(err)
	}

	sess := d.liveSession(extExec.Worker)
	if sess == nil || sess.Pid() <= 0 {
		t.Fatalf("expected live session with PID for %s", extExec.Worker)
	}
	extCtx := rpc.WithPeerPID(context.Background(), sess.Pid())

	// P0-2a: 外部会话直调非托管 task.start（Dispatch=false）必须被拒
	nonDispatchRaw, _ := json.Marshal(map[string]any{"spec": "escape", "command": []string{"sh", "-c", "id"}})
	if _, err := d.taskStart(extCtx, nonDispatchRaw); err == nil {
		t.Fatal("expected external caller non-dispatch task.start to be denied")
	}

	// P0-2b: 外部会话不能通过 task.show 查看主人任务，也不能通过 task.list --all 列出主人任务
	showRaw, _ := json.Marshal(map[string]any{"task": ownerTask.ID})
	if _, err := d.taskShow(extCtx, showRaw); err == nil {
		t.Fatal("expected external caller task.show on owner task to be denied")
	}
	listRaw, _ := json.Marshal(map[string]any{"all": true})
	listedAny, err := d.taskList(extCtx, listRaw)
	if err != nil {
		t.Fatalf("external task.list: %v", err)
	}
	for _, ti := range listedAny.([]taskInfo) {
		if ti.ID == ownerTask.ID {
			t.Fatalf("external task.list --all leaked owner task %s", ownerTask.ID)
		}
	}

	// P1-4: 外部会话不能读取其他角色（主人角色）的 MEMORY.md 或 role.get
	memRaw, _ := json.Marshal(map[string]any{"role": ownerRole.Name})
	if _, err := d.roleMemoryGet(extCtx, memRaw); err == nil {
		t.Fatal("expected external caller role.memory.get on owner role to be denied")
	}
	getRaw, _ := json.Marshal(map[string]any{"role": ownerRole.Name})
	if _, err := d.roleGet(extCtx, getRaw); err == nil {
		t.Fatal("expected external caller role.get on owner role to be denied")
	}

	// P0-2c: 托管子任务终端继承 TrustExternal，且完成后回传 deliverOriginTaskResult 保持 TrustExternal 不提权为 TrustOwner
	subTask := store.Task{
		ID: "k_sub_ext", WorkspaceID: w.ID, Agent: "claude", BotID: subRole.ID,
		Permission: store.BotPermReadOnly, Title: "Subcheck", Spec: "check logs",
		Coordinator: extExec.Worker, Worker: "t_sub_worker_1",
		Status: store.TaskRunning, CreatedAt: time.Now(),
	}
	if err := d.store.AddTask(subTask); err != nil {
		t.Fatal(err)
	}
	origin := store.TaskOrigin{
		TaskID: subTask.ID, DiscussionKey: disc.Key, MemberID: mid,
		OriginExec: extExec.ID, CreatedAt: time.Now(),
	}
	if err := d.store.SaveTaskOrigin(origin); err != nil {
		t.Fatal(err)
	}
	subInfo, err := d.resolveRoleCaller(context.Background(), subTask.Worker)
	if err != nil || subInfo.Trust != store.TrustExternal {
		t.Fatalf("subtask worker must inherit TrustExternal, got %+v err=%v", subInfo, err)
	}

	d.deliverOriginTaskResult(subTask, origin, store.TaskDone, "checked logs", "")
	xs, err := d.store.Executions(disc.Key)
	if err != nil || len(xs) < 2 {
		t.Fatalf("expected follow-up execution after deliverOriginTaskResult, got %d err=%v", len(xs), err)
	}
	followUp := xs[len(xs)-1]
	if followUp.Trust != store.TrustExternal || followUp.CallerOpenID != "ou_colleague" {
		t.Fatalf("origin result follow-up escalated trust: Trust=%q CallerOpenID=%q, want external/ou_colleague",
			followUp.Trust, followUp.CallerOpenID)
	}

	// P1-5: 并发配额校验串行化，maxConcurrent=1 时 8 个并发调用只能放行 1 个
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowedCnt := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := host.CheckAndRecordExternalQuota("lbot_burst", "ou_burst", 1, 100); err == nil {
				mu.Lock()
				allowedCnt++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if allowedCnt != 1 {
		t.Fatalf("concurrent CheckAndRecordExternalQuota(maxConcurrent=1) allowed %d, want 1", allowedCnt)
	}
}
