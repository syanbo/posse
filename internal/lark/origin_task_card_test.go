package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"posse/internal/rpc"
	"posse/internal/store"
)

type originTaskExtHost struct {
	*commandExtHost
	originTasks map[string]*OriginTaskRef
	order       []string
	nextRetry   int
	retryErr    error
	stopCalls   []string
	stopActors  []string
	retryCalls  []string
	retryActors []string
}

func newOriginTaskExtHost() *originTaskExtHost {
	return &originTaskExtHost{
		commandExtHost: newCommandExtHost(),
		originTasks:    map[string]*OriginTaskRef{},
	}
}

func (h *originTaskExtHost) addOriginTask(ref OriginTaskRef) {
	cp := ref
	h.originTasks[ref.ID] = &cp
	h.order = append(h.order, ref.ID)
	h.syncRunningTasks()
}

func (h *originTaskExtHost) syncRunningTasks() {
	var out []RunningTaskRef
	for _, id := range h.order {
		tk := h.originTasks[id]
		if tk != nil && tk.Status == store.TaskRunning {
			out = append(out, RunningTaskRef{
				ID:        tk.ID,
				Title:     tk.Title,
				Agent:     "antigravity",
				Model:     "gemini-4-neon",
				Status:    tk.Status,
				CreatedAt: tk.CreatedAt,
			})
		}
	}
	h.runningTasks = out
}

func (h *originTaskExtHost) OriginTasksForExec(discKey, originExec string) []OriginTaskRef {
	var out []OriginTaskRef
	for _, id := range h.order {
		tk := h.originTasks[id]
		if tk != nil && tk.DiscussionKey == discKey && tk.OriginExec == originExec {
			out = append(out, *tk)
		}
	}
	return out
}

func (h *originTaskExtHost) OriginTaskByID(taskID string) (OriginTaskRef, bool) {
	tk, ok := h.originTasks[taskID]
	if !ok || tk == nil {
		return OriginTaskRef{}, false
	}
	return *tk, true
}

func (h *originTaskExtHost) StopOriginTask(_ store.LarkBinding, taskID, operatorID, operatorName string) (OriginTaskRef, bool, error) {
	h.stopCalls = append(h.stopCalls, taskID)
	h.stopActors = append(h.stopActors, operatorID+":"+operatorName)
	tk, ok := h.originTasks[taskID]
	if !ok || tk == nil {
		return OriginTaskRef{}, false, errors.New("task not found")
	}
	if tk.Status != store.TaskRunning {
		return *tk, false, nil
	}
	tk.Status = store.TaskStopped
	tk.StoppedBy = operatorID
	tk.StoppedByName = operatorName
	h.syncRunningTasks()
	return *tk, true, nil
}

func (h *originTaskExtHost) RetryOriginTask(_ store.LarkBinding, taskID string, _ bool, operatorID, operatorName string) (OriginTaskRef, error) {
	h.retryCalls = append(h.retryCalls, taskID)
	h.retryActors = append(h.retryActors, operatorID+":"+operatorName)
	tk, ok := h.originTasks[taskID]
	if !ok || tk == nil {
		return OriginTaskRef{}, errors.New("task not found")
	}
	if h.retryErr != nil {
		return *tk, h.retryErr
	}
	if tk.Retried {
		return *tk, store.ErrRetried
	}
	if tk.Archived {
		return *tk, store.ErrArchived
	}
	tk.Retried = true
	h.nextRetry++
	newID := fmt.Sprintf("k_retry_%d", h.nextRetry)
	next := OriginTaskRef{
		ID:            newID,
		Title:         tk.Title,
		Status:        store.TaskRunning,
		DiscussionKey: tk.DiscussionKey,
		MemberID:      tk.MemberID,
		OriginExec:    tk.OriginExec,
		RetryOf:       taskID,
		RetriedByName: operatorName,
		CreatedAt:     time.Now(),
	}
	h.addOriginTask(next)
	return next, nil
}

func TestOriginTaskCardLifecycleAndGroupPermissions(t *testing.T) {
	fc := &fakeClient{}
	fh := newOriginTaskExtHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "p1", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{
			{ChatID: "oc_triage", TriggerPolicy: TriggerGroup},
		},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.recordSenderName("p1", "ou_colleague", "谢建")
	binding := store.LarkBinding{
		BotID: "b1", ChatID: "oc_triage", ChatType: "group",
		DiscussionKey: "self/d_triage", MemberID: "mem_mark",
		Agent: "antigravity", WorkspaceID: "w_1", Active: true,
	}
	fh.bindings[fh.bkey("b1", "oc_triage")] = binding
	fh.execSnaps["x_dispatch"] = ExecSnap{
		ID: "x_dispatch", Discussion: binding.DiscussionKey,
		Agent: "antigravity", Workspace: "Works/main", State: store.ExecDone,
	}
	fh.replies = map[string]string{
		"x_dispatch": "已受理并派单给 **猎荒者 · 飞雪**（`k_1`）排查中。",
	}
	fh.addOriginTask(OriginTaskRef{
		ID: "k_1", Title: "报障 2473", Status: store.TaskRunning,
		DiscussionKey: binding.DiscussionKey, MemberID: binding.MemberID, OriginExec: "x_dispatch",
		CreatedAt: time.Now(),
	})

	// 1. 马克受理轮次完结时，因存在运行中子任务 k_1，卡片应保持蓝卡「运行中」并带红色「停止」按钮
	gw.OnExecFinished(binding.DiscussionKey, "x_dispatch", "done", fh.replies["x_dispatch"])
	if len(fc.sent) == 0 {
		t.Fatal("expected dispatched receipt card to be sent")
	}
	savedCard, err := fh.GetCard("result", "x_dispatch")
	if err != nil || savedCard.CardMsgID == "" {
		t.Fatalf("expected saved result card with message id, got %+v err=%v", savedCard, err)
	}
	cardMsgID := savedCard.CardMsgID
	firstCard := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(firstCard, `"template":"blue"`) || !strings.Contains(firstCard, `"action":"task_stop"`) || !strings.Contains(firstCard, `"taskId":"k_1"`) {
		t.Fatalf("expected blue running card with task_stop for k_1, got: %s", firstCard)
	}

	// 2. triggerPolicy=group 群内，普通同事点击「停止」应放行并原地刷新为灰卡「已停止」+「重试」按钮
	stopPayload, _ := json.Marshal(map[string]string{
		"action": "task_stop", "botId": "b1", "execId": "x_dispatch", "taskId": "k_1",
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_stop_1", OperatorID: "ou_colleague", ChatID: "oc_triage", MessageID: cardMsgID, ActionValue: string(stopPayload),
	})
	if len(fh.stopCalls) != 1 || fh.stopCalls[0] != "k_1" {
		t.Fatalf("expected colleague stop to cancel k_1, stopCalls=%v", fh.stopCalls)
	}
	if len(fh.stopActors) != 1 || fh.stopActors[0] != "ou_colleague:谢建" {
		t.Fatalf("expected stop operator metadata ou_colleague:谢建, got %v", fh.stopActors)
	}
	if len(fc.patched) == 0 {
		t.Fatal("expected receipt card to be patched after task_stop")
	}
	stoppedCard := fc.patched[len(fc.patched)-1].cardJSON
	if !strings.Contains(stoppedCard, `"template":"grey"`) || !strings.Contains(stoppedCard, `"action":"task_retry"`) || !strings.Contains(stoppedCard, `"taskId":"k_1"`) {
		t.Fatalf("expected grey stopped card with task_retry for k_1, got: %s", stoppedCard)
	}
	if !strings.Contains(stoppedCard, tr("Stopped subtask")) || !strings.Contains(stoppedCard, "谢建") {
		t.Fatalf("expected stopped subtask note with operator name in card, got: %s", stoppedCard)
	}
	if strings.Contains(stoppedCard, `"action":"task_stop"`) {
		t.Fatalf("stopped card must not keep task_stop button: %s", stoppedCard)
	}

	// 3. 并发满载时点「重试」应把 *rpc.Error 按系统语言正确本地化，且保留卡片重试态
	fh.retryErr = rpc.Errorf(rpc.CodeConflict, "too many active dispatched tasks (%d/%d); wait for one to finish", 3, 3)
	retryPayload, _ := json.Marshal(map[string]string{
		"action": "task_retry", "botId": "b1", "execId": "x_dispatch", "taskId": "k_1",
	})
	sentBefore := len(fc.sent)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_retry_full", OperatorID: "ou_colleague", ChatID: "oc_triage", MessageID: cardMsgID, ActionValue: string(retryPayload),
	})
	wantCapNotice := trErr(fh.retryErr)
	if len(fc.sent) <= sentBefore || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, wantCapNotice) || strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, "too many active dispatched tasks") {
		t.Fatalf("expected localized concurrency cap notice %q on full retry, sent=%+v", wantCapNotice, fc.sent[sentBefore:])
	}
	fh.retryErr = nil

	// 3.5 转发卡片防御：缺少顶层 ev.ChatID（仅依赖载荷 chatId）或 ev.MessageID 变成转发副本 ID 均须拒绝非主人操作
	fwdPayload, _ := json.Marshal(map[string]string{
		"action": "task_retry", "botId": "b1", "execId": "x_dispatch", "taskId": "k_1", "chatId": "oc_triage",
	})
	retryCountBefore := len(fh.retryCalls)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_fwd_empty_chat", OperatorID: "ou_outsider", ChatID: "", MessageID: cardMsgID, ActionValue: string(fwdPayload),
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_fwd_wrong_msg", OperatorID: "ou_colleague", ChatID: "oc_triage", MessageID: "om_forwarded_copy", ActionValue: string(fwdPayload),
	})
	if len(fh.retryCalls) != retryCountBefore {
		t.Fatalf("forwarded card copy or empty ev.ChatID must be rejected, retryCalls=%v", fh.retryCalls)
	}

	// 4. 普通同事再次点「重试」成功启动 k_retry_1，卡片原地刷回蓝卡「运行中」+ 指向新任务的「停止」按钮
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_retry_ok", OperatorID: "ou_colleague", ChatID: "oc_triage", MessageID: cardMsgID, ActionValue: string(retryPayload),
	})
	retriedCard := fc.patched[len(fc.patched)-1].cardJSON
	if !strings.Contains(retriedCard, `"template":"blue"`) || !strings.Contains(retriedCard, `"action":"task_stop"`) || !strings.Contains(retriedCard, `"taskId":"k_retry_1"`) {
		t.Fatalf("expected blue card with task_stop for k_retry_1, got: %s", retriedCard)
	}
	if !strings.Contains(retriedCard, "k_retry_1") || !strings.Contains(retriedCard, "谢建") {
		t.Fatalf("expected retried subtask hint with operator name in card, got: %s", retriedCard)
	}

	// 5. 重复点击旧 k_1 重试应提示「该子任务已经重试过了。」
	sentBefore = len(fc.sent)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_retry_dup", OperatorID: "ou_colleague", ChatID: "oc_triage", MessageID: cardMsgID, ActionValue: string(retryPayload),
	})
	if len(fc.sent) <= sentBefore || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, tr("This task has already been retried.")) {
		t.Fatalf("expected already-retried notice, sent=%+v", fc.sent[sentBefore:])
	}

	// 6. 新子任务 k_retry_1 完成后触发 OnOriginTaskUpdated，受理卡原地收拢为绿卡「已完成」并移除按钮
	fh.originTasks["k_retry_1"].Status = store.TaskDone
	fh.syncRunningTasks()
	gw.OnOriginTaskUpdated(binding.DiscussionKey, "x_dispatch")
	doneCard := fc.patched[len(fc.patched)-1].cardJSON
	if !strings.Contains(doneCard, `"template":"green"`) || strings.Contains(doneCard, `"action":"task_stop"`) || strings.Contains(doneCard, `"action":"task_retry"`) {
		t.Fatalf("expected clean green done card without task buttons, got: %s", doneCard)
	}

	// 7. 外部会话（IsExternal=true）受理卡刷新不得泄露本机工作区名称，且自定义蓝头富卡完成后必须切回绿头
	fh.execSnaps["x_ext"] = ExecSnap{
		ID: "x_ext", Discussion: binding.DiscussionKey,
		Agent: "antigravity", Workspace: "SecretRepo/main", State: store.ExecDone, IsExternal: true,
	}
	fh.replies["x_ext"] = "外部派单受理中"
	fh.addOriginTask(OriginTaskRef{
		ID: "k_ext_1", Title: "外部单", Status: store.TaskRunning,
		DiscussionKey: binding.DiscussionKey, MemberID: binding.MemberID, OriginExec: "x_ext",
		CreatedAt: time.Now(),
	})
	blueSpec := `{"schema":"2.0","header":{"title":{"tag":"plain_text","content":"已受理排查中"},"template":"blue"},"body":{"elements":[{"tag":"markdown","content":"派单中"}]}}`
	gw.OnExecFinishedWithCard(binding.DiscussionKey, "x_ext", "done", fh.replies["x_ext"], blueSpec)
	fh.originTasks["k_ext_1"].Status = store.TaskDone
	fh.syncRunningTasks()
	gw.OnOriginTaskUpdated(binding.DiscussionKey, "x_ext")
	extDone := fc.patched[len(fc.patched)-1].cardJSON
	if strings.Contains(extDone, "SecretRepo/main") {
		t.Fatalf("external card refresh leaked workspace label: %s", extDone)
	}
	if !strings.Contains(extDone, `"template":"green"`) {
		t.Fatalf("custom blue-header dispatched card must turn green when all tasks done: %s", extDone)
	}
}

func TestOriginTaskControlPermissionsAndTasksCard(t *testing.T) {
	fc := &fakeClient{}
	fh := newOriginTaskExtHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "p1", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{
			{ChatID: "oc_self", TriggerPolicy: TriggerSelf},
			{ChatID: "oc_group", TriggerPolicy: TriggerGroup},
		},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.recordSenderName("p1", "ou_colleague", "谢建")

	// 1. triggerPolicy=self 群：非主人点 task_stop / task_retry 均被拒绝并收到明确轻提示
	selfBind := store.LarkBinding{
		BotID: "b1", ChatID: "oc_self", ChatType: "group",
		DiscussionKey: "self/d_self", MemberID: "mem_self",
		Agent: "antigravity", WorkspaceID: "w_1", Active: true,
	}
	fh.bindings[fh.bkey("b1", "oc_self")] = selfBind
	fh.addOriginTask(OriginTaskRef{
		ID: "k_self", Title: "私密任务", Status: store.TaskRunning,
		DiscussionKey: selfBind.DiscussionKey, MemberID: selfBind.MemberID, OriginExec: "x_self",
		CreatedAt: time.Now(),
	})
	stopSelf, _ := json.Marshal(map[string]string{"action": "task_stop", "botId": "b1", "execId": "x_self", "taskId": "k_self"})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_self_deny_stop", OperatorID: "ou_colleague", ChatID: "oc_self", MessageID: "om_c1", ActionValue: string(stopSelf),
	})
	if len(fh.stopCalls) != 0 {
		t.Fatalf("non-owner must not stop self-only chat task, stopCalls=%v", fh.stopCalls)
	}
	if len(fc.sent) == 0 || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, tr("You do not have permission to stop this task.")) {
		t.Fatalf("expected stop permission denied notice, sent=%+v", fc.sent)
	}
	retrySelf, _ := json.Marshal(map[string]string{"action": "task_retry", "botId": "b1", "execId": "x_self", "taskId": "k_self"})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_self_deny_retry", OperatorID: "ou_colleague", ChatID: "oc_self", MessageID: "om_c1", ActionValue: string(retrySelf),
	})
	if len(fh.retryCalls) != 0 {
		t.Fatalf("non-owner must not retry self-only chat task, retryCalls=%v", fh.retryCalls)
	}

	// 2. 跨群转发卡片：将 oc_self 的任务按钮转发到 oc_group 回调应被拒绝
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_cross_chat", OperatorID: "ou_colleague", ChatID: "oc_group", MessageID: "om_fwd", ActionValue: string(stopSelf),
	})
	if len(fh.stopCalls) != 0 {
		t.Fatalf("cross-chat forwarded card must be denied, stopCalls=%v", fh.stopCalls)
	}

	// 3. `/tasks` 卡片带每个任务的独立停止按钮，群成员点停其中 1 单后 `/tasks` 卡片原地刷新为剩余任务
	grpBind := store.LarkBinding{
		BotID: "b1", ChatID: "oc_group", ChatType: "group",
		DiscussionKey: "self/d_grp", MemberID: "mem_grp",
		Agent: "antigravity", WorkspaceID: "w_1", Active: true,
	}
	fh.bindings[fh.bkey("b1", "oc_group")] = grpBind
	fh.originTasks = map[string]*OriginTaskRef{}
	fh.order = nil
	fh.addOriginTask(OriginTaskRef{
		ID: "k_g1", Title: "报障 A", Status: store.TaskRunning,
		DiscussionKey: grpBind.DiscussionKey, MemberID: grpBind.MemberID, OriginExec: "x_g1", CreatedAt: time.Now(),
	})
	fh.addOriginTask(OriginTaskRef{
		ID: "k_g2", Title: "报障 B", Status: store.TaskRunning,
		DiscussionKey: grpBind.DiscussionKey, MemberID: grpBind.MemberID, OriginExec: "x_g2", CreatedAt: time.Now(),
	})

	sentBefore := len(fc.sent)
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_tasks_cmd", ChatID: "oc_group", ChatType: "group",
		SenderID: "ou_colleague", MessageType: "text", Content: "@Keke /tasks",
		Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fc.sent) <= sentBefore {
		t.Fatal("expected /tasks card reply")
	}
	tasksCardMsgID := "om_tasks_card_1"
	tasksCard := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(tasksCard, `"taskId":"k_g1"`) || !strings.Contains(tasksCard, `"taskId":"k_g2"`) || !strings.Contains(tasksCard, `"fromTasks":"1"`) {
		t.Fatalf("expected /tasks card with per-task stop buttons, got: %s", tasksCard)
	}

	stopFromTasks, _ := json.Marshal(map[string]string{
		"action": "task_stop", "botId": "b1", "taskId": "k_g1", "chatId": "oc_group", "fromTasks": "1",
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_stop_from_tasks", OperatorID: "ou_colleague", ChatID: "oc_group", MessageID: tasksCardMsgID, ActionValue: string(stopFromTasks),
	})
	if fh.originTasks["k_g1"].Status != store.TaskStopped || fh.originTasks["k_g2"].Status != store.TaskRunning {
		t.Fatalf("expected only k_g1 stopped, got k_g1=%s k_g2=%s", fh.originTasks["k_g1"].Status, fh.originTasks["k_g2"].Status)
	}
	if len(fc.patched) == 0 {
		t.Fatal("expected /tasks card to be patched with remaining tasks")
	}
	refreshedTasksCard := fc.patched[len(fc.patched)-1].cardJSON
	if strings.Contains(refreshedTasksCard, "k_g1") || !strings.Contains(refreshedTasksCard, "k_g2") {
		t.Fatalf("expected refreshed /tasks card to show only k_g2, got: %s", refreshedTasksCard)
	}

	// 4. 操作人昵称含 HTML 标签、换行、反引号或 Markdown 链接方括号时须被安全清洗，不得破坏卡片 Markdown 与 JSON 结构
	_, _, note, _, ok := resolveDispatchedTaskControls("b1", "x_san", []OriginTaskRef{{
		ID: "k_san", Status: store.TaskStopped, StoppedByName: "<font>[恶意](https://evil)\n`昵称`</font>",
	}})
	if !ok || strings.ContainsAny(note, "<>\n[]") || !strings.Contains(note, "恶意") || !strings.Contains(note, "昵称") {
		t.Fatalf("expected sanitized operator note without angle brackets/newlines/brackets, got ok=%v note=%q", ok, note)
	}

	// 5. 并行双子任务：kA 原始运行 + kB 已重试为 kB2，只标 kB2 为「已重试子任务」，绝不误标兄弟 kA
	_, _, parNote, _, parOK := resolveDispatchedTaskControls("b1", "x_par", []OriginTaskRef{
		{ID: "k_a", Status: store.TaskRunning},
		{ID: "k_b", Status: store.TaskStopped, Retried: true},
		{ID: "k_b2", Status: store.TaskRunning, RetryOf: "k_b", RetriedByName: "谢建"},
	})
	if !parOK || strings.Contains(parNote, "k_a") || !strings.Contains(parNote, "k_b2") || !strings.Contains(parNote, "谢建") {
		t.Fatalf("expected only retried k_b2 in retried note, got ok=%v note=%q", parOK, parNote)
	}

	// 6. 自定义标题富卡下「k1 停止 + k2 失败」混合终态：同时显示失败与停止注记，不吞掉失败信息
	customSpec := `{"schema":"2.0","header":{"title":{"tag":"plain_text","content":"已受理 · 并行排查中"},"template":"blue"},"body":{"elements":[{"tag":"markdown","content":"派单中"}]}}`
	mixedCard, _, usedCustom := BuildResultCardWithOptions("b1", "马克", "Gemini", "", "x_mix", "done", "10s", 1, "派单中", customSpec, nil, "", ResultCardOptions{
		DispatchedTasks: []OriginTaskRef{
			{ID: "k_1", Status: store.TaskStopped, StoppedByName: "谢建"},
			{ID: "k_2", Status: store.TaskFailed},
		},
	})
	if !usedCustom || !strings.Contains(mixedCard, `"template":"red"`) ||
		!strings.Contains(mixedCard, tr("Failed subtask")) || !strings.Contains(mixedCard, "k_2") ||
		!strings.Contains(mixedCard, tr("Stopped subtask")) || !strings.Contains(mixedCard, "k_1") || !strings.Contains(mixedCard, "谢建") {
		t.Fatalf("expected custom mixed terminal card to show both failed and stopped subtasks, got: %s", mixedCard)
	}
}

func TestGroupExecCardTitleOmitsRedundantGroupName(t *testing.T) {
	fc := &fakeClient{}
	fh := newOriginTaskExtHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "p1", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{
			{ChatID: "oc_triage", Name: "报障排查", TriggerPolicy: TriggerGroup},
		},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	binding := store.LarkBinding{
		BotID: "b1", ChatID: "oc_triage", ChatType: "group",
		DiscussionKey: "self/d_triage", MemberID: "mem_mark",
		Agent: "antigravity", WorkspaceID: "w_1", Active: true,
	}
	fh.bindings[fh.bkey("b1", "oc_triage")] = binding

	// 有角色名时直接显示角色名，不再拼群名「报障排查」
	fh.execSnaps["x_named"] = ExecSnap{
		ID: "x_named", Discussion: binding.DiscussionKey,
		MemberName: "猎荒者 · 马克", Agent: "antigravity", Workspace: "Works/main", State: store.ExecDone,
	}
	fh.replies = map[string]string{"x_named": "排查完成"}
	gw.OnExecFinished(binding.DiscussionKey, "x_named", "done", "排查完成")
	namedCard := fc.sent[len(fc.sent)-1].cardJSON
	if strings.Contains(namedCard, "报障排查") {
		t.Fatalf("group card title should omit redundant group name, got: %s", namedCard)
	}
	if !strings.Contains(namedCard, "猎荒者 · 马克") {
		t.Fatalf("group card title should show member name, got: %s", namedCard)
	}

	// 无角色名时回退机器人原名 Keke，而不是群名「报障排查」
	fh.execSnaps["x_fallback"] = ExecSnap{
		ID: "x_fallback", Discussion: binding.DiscussionKey,
		Agent: "antigravity", Workspace: "Works/main", State: store.ExecDone,
	}
	fh.replies["x_fallback"] = "已完成"
	gw.OnExecFinished(binding.DiscussionKey, "x_fallback", "done", "已完成")
	fbCard := fc.sent[len(fc.sent)-1].cardJSON
	if strings.Contains(fbCard, "报障排查") || !strings.Contains(fbCard, "Keke") {
		t.Fatalf("fallback card title should use bot name Keke without group name, got: %s", fbCard)
	}
}
