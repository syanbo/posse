package lark

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"posse/internal/store"
)

const (
	taskChatIDPrefix        = "task:"
	maxTaskStepsPerRun      = 32
	taskStepFlushBatchSize  = 4
	taskStepFlushInterval   = 5 * time.Second
	taskToolStepWindow      = 30 * time.Second
	taskReconcileInterval   = 15 * time.Second
	maxTaskWriteRetries     = 6
	defaultTaskMaxConc      = 2
	defaultTaskRatePerHour  = 20
	taskDeniedCommentNotice = "You do not have permission to trigger this local Agent via Feishu tasks or comments. Only the app owner or allowlisted users may trigger it."
)

// taskRunStore 由 Daemon 实现，持久化飞书任务智能体的运行态与幂等回写记录。
type taskRunStore interface {
	SaveTaskRun(r store.LarkTaskRun) error
	GetTaskRun(botID, taskGUID string) (store.LarkTaskRun, error)
	GetTaskRunByDiscussion(discKey string) (store.LarkTaskRun, error)
	ListTaskRunsByStates(botID string, states ...string) ([]store.LarkTaskRun, error)
}

// taskControlledStore 扩展受控执行命令持久化、代际 CAS 与原生结果意图查询。
type taskControlledStore interface {
	SaveTaskRunCAS(r store.LarkTaskRun, expectedGen int64) error
	ListTaskRunsForReconcile(botID string) ([]store.LarkTaskRun, error)
	GetTaskCommand(botID, taskGUID, executionID string) (store.LarkTaskCommand, error)
	SaveTaskCommand(c store.LarkTaskCommand) error
	GetTaskExecResult(execID string) (store.LarkTaskExecResult, error)
}

// taskControlHost 扩展单目标幂等入队、条件停止、三态执行快照与只读事件查询。
type taskControlHost interface {
	EnqueueTaskOnce(binding store.LarkBinding, clientID, body, metaHeader string, attachments []string, isOwner bool, callerOpenID, callerAppID, senderName string) (string, error)
	StopTaskExecIfCurrent(execID, reason string) (store.TaskStopResult, error)
	ExecutionSnapshotDetailed(execID string) (ExecSnap, bool, error)
	HasEvent(botID, eventKey string) (bool, error)
}

// taskAllowedRootsProvider 由 Daemon 实现，返回某讨论/工作区允许上传 task_delivery 文件的根目录列表。
type taskAllowedRootsProvider interface {
	TaskDeliveryAllowedRoots(discKey, workspaceID string) []string
}

type taskPrepEntry struct {
	executionID string
	cancel      context.CancelFunc
}

type activeTaskExec struct {
	botID        string
	profile      string
	taskGUID     string
	discKey      string
	execID       string
	executionID  string
	generation   int64
	isExternal   bool
	syncSteps    bool
	lastPhase    string
	lastTool     string
	lastToolAt   time.Time
	lastStepText string
	pendingSteps []TaskStep
	lastFlushAt  time.Time
	stepSeq      int
	stepCount    int
	mu           sync.Mutex
	closed       bool
	superseded   bool
}

// TaskChatID 将飞书 task_guid 编码为 Posse LarkBinding.ChatID。
func TaskChatID(taskGUID string) string {
	return taskChatIDPrefix + strings.TrimSpace(taskGUID)
}

// ParseTaskChatID 从 LarkBinding.ChatID 解析飞书 task_guid。
func ParseTaskChatID(chatID string) (string, bool) {
	if guid, ok := strings.CutPrefix(strings.TrimSpace(chatID), taskChatIDPrefix); ok && guid != "" {
		return guid, true
	}
	return "", false
}

func (g *Gateway) taskClient() (TaskClient, bool) {
	tc, ok := g.client.(TaskClient)
	return tc, ok
}

func (g *Gateway) taskRunStore() (taskRunStore, bool) {
	ts, ok := g.host.(taskRunStore)
	return ts, ok
}

func (g *Gateway) taskControlledStore() (taskControlledStore, bool) {
	cs, ok := g.host.(taskControlledStore)
	return cs, ok
}

func (g *Gateway) taskControlHost() (taskControlHost, bool) {
	ch, ok := g.host.(taskControlHost)
	return ch, ok
}

func (g *Gateway) lockTaskGUID(botID, taskGUID string) func() {
	key := botID + "\x00" + taskGUID
	g.mu.Lock()
	if g.taskLocks == nil {
		g.taskLocks = map[string]*sync.Mutex{}
	}
	mu := g.taskLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		g.taskLocks[key] = mu
	}
	g.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func (g *Gateway) registerTaskPrepCancel(botID, taskGUID, executionID string, cancel context.CancelFunc) {
	key := botID + "\x00" + taskGUID
	g.mu.Lock()
	if g.taskPrepCancels == nil {
		g.taskPrepCancels = map[string]taskPrepEntry{}
	}
	g.taskPrepCancels[key] = taskPrepEntry{executionID: executionID, cancel: cancel}
	g.mu.Unlock()
}

func (g *Gateway) clearTaskPrepCancel(botID, taskGUID, executionID string) {
	key := botID + "\x00" + taskGUID
	g.mu.Lock()
	if cur, ok := g.taskPrepCancels[key]; ok && cur.executionID == executionID {
		delete(g.taskPrepCancels, key)
	}
	g.mu.Unlock()
}

func (g *Gateway) cancelTaskPrep(botID, taskGUID, matchExecutionID string) {
	key := botID + "\x00" + taskGUID
	g.mu.Lock()
	cur, ok := g.taskPrepCancels[key]
	var cancel context.CancelFunc
	if ok && (matchExecutionID == "" || cur.executionID == matchExecutionID) {
		cancel = cur.cancel
		delete(g.taskPrepCancels, key)
	}
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (g *Gateway) setTaskWriteError(botID, msg string) {
	g.mu.Lock()
	if r := g.runners[botID]; r != nil {
		r.mu.Lock()
		r.taskWriteErr = strings.TrimSpace(msg)
		r.mu.Unlock()
	}
	g.mu.Unlock()
}

func (g *Gateway) botAppIDForTask(bot BotConfig) string {
	g.mu.Lock()
	r := g.runners[bot.ID]
	g.mu.Unlock()
	if r != nil {
		r.mu.Lock()
		appID := strings.TrimSpace(r.ident.BotAppID)
		r.mu.Unlock()
		if appID != "" {
			return appID
		}
	}
	return ""
}

func (g *Gateway) getTaskCommand(botID, taskGUID, executionID string) (store.LarkTaskCommand, bool, error) {
	if executionID == "" {
		return store.LarkTaskCommand{}, false, nil
	}
	if cs, ok := g.taskControlledStore(); ok {
		cmd, err := cs.GetTaskCommand(botID, taskGUID, executionID)
		if errors.Is(err, store.ErrNotFound) {
			return store.LarkTaskCommand{}, false, nil
		}
		if err != nil {
			return store.LarkTaskCommand{}, false, err
		}
		return cmd, true, nil
	}
	key := botID + "\x00" + taskGUID + "\x00" + executionID
	g.mu.Lock()
	cmd, ok := g.memTaskCmds[key]
	g.mu.Unlock()
	return cmd, ok, nil
}

func (g *Gateway) saveTaskCommand(cmd store.LarkTaskCommand) error {
	if cmd.BotID == "" || cmd.TaskGUID == "" || cmd.ExecutionID == "" {
		return nil
	}
	if cs, ok := g.taskControlledStore(); ok {
		return cs.SaveTaskCommand(cmd)
	}
	key := cmd.BotID + "\x00" + cmd.TaskGUID + "\x00" + cmd.ExecutionID
	g.mu.Lock()
	if g.memTaskCmds == nil {
		g.memTaskCmds = map[string]store.LarkTaskCommand{}
	}
	prev := g.memTaskCmds[key]
	if prev.StopSeen {
		cmd.StopSeen = true
	}
	if prev.StartReported {
		cmd.StartReported = true
	}
	if prev.StopReported {
		cmd.StopReported = true
	}
	if prev.TerminalReported {
		cmd.TerminalReported = true
	}
	if cmd.StartDecision == "" {
		cmd.StartDecision = prev.StartDecision
	}
	if cmd.StopDecision == "" {
		cmd.StopDecision = prev.StopDecision
	}
	if cmd.SupersededBy == "" {
		cmd.SupersededBy = prev.SupersededBy
	}
	if cmd.TerminalState == "" {
		cmd.TerminalState = prev.TerminalState
	}
	cmd.UpdatedAt = g.now()
	g.memTaskCmds[key] = cmd
	g.mu.Unlock()
	return nil
}

// classifyTaskEventTypes 将飞书 task.task.update_user_access_v2 事件类型归一化为内部事件种类。
// 同时包含 task_agent_start 与 task_agent_stop 为非法冲突事件，返回空串忽略。
func classifyTaskEventTypes(types []string) string {
	hasStart := false
	hasStop := false
	hasCreate := false
	hasReminder := false
	hasComment := false
	hasClosed := false
	hasAssign := false
	for _, t := range types {
		switch strings.TrimSpace(t) {
		case "":
			continue
		case "task_agent_start":
			hasStart = true
		case "task_agent_stop":
			hasStop = true
		case "task_deleted":
			hasClosed = true
		case "task_comment_create", "task_comment_reply", "task_comment_update":
			hasComment = true
		case "task_create":
			hasCreate = true
		case "task_reminder_fire":
			hasReminder = true
		case "task_assignees_update":
			hasAssign = true
		}
	}
	if hasStart && hasStop {
		return ""
	}
	if hasClosed {
		return "task_deleted"
	}
	if hasStart {
		return "task_agent_start"
	}
	if hasStop {
		return "task_agent_stop"
	}
	if hasComment {
		return "task_comment"
	}
	if hasCreate {
		return "task_create"
	}
	if hasReminder {
		return "task_reminder_fire"
	}
	if hasAssign {
		return "task_assignees_update"
	}
	return ""
}

func taskHasAppAssignee(task TaskDetail, appID string) bool {
	appID = strings.TrimSpace(appID)
	for _, m := range task.Members {
		if !strings.EqualFold(strings.TrimSpace(m.Type), "app") || !strings.EqualFold(strings.TrimSpace(m.Role), "assignee") {
			continue
		}
		if appID == "" || strings.TrimSpace(m.ID) == appID {
			return true
		}
	}
	return false
}

// isOlderOrEqualControlledStart 使用十进制大整数比较事件 create_time，防乱序旧 START 覆盖新轮次。
// 仅当存在明确旧时间戳且 incoming 非纯数字或 <= current 时 fail-closed 返回 true。
func isOlderOrEqualControlledStart(incoming, current string) bool {
	current = strings.TrimSpace(current)
	if current == "" {
		return false
	}
	incoming = strings.TrimSpace(incoming)
	if incoming == "" {
		return true
	}
	incNum, ok1 := parseDecimalBigInt(incoming)
	curNum, ok2 := parseDecimalBigInt(current)
	if !ok1 || !ok2 {
		return true
	}
	return incNum.Cmp(curNum) <= 0
}

func parseDecimalBigInt(s string) (*big.Int, bool) {
	if s == "" {
		return nil, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return nil, false
		}
	}
	v, ok := new(big.Int).SetString(s, 10)
	return v, ok
}

func writeCtxForRun(run store.LarkTaskRun) TaskWriteContext {
	if strings.TrimSpace(run.ExecutionID) == "" {
		return TaskWriteContext{}
	}
	return TaskWriteContext{TaskGUID: run.TaskGUID, ExecutionID: run.ExecutionID}
}

func (g *Gateway) handleTaskEventRaw(ctx context.Context, bot BotConfig, raw []byte) {
	ev, ok := ParseTaskEvent(raw)
	if !ok {
		log.Printf("lark task agent %s drop unparsed event: %s", bot.Name, redactTaskSensitiveText(truncateRunes(strings.TrimSpace(string(raw)), 200)))
		return
	}
	g.HandleTaskEvent(ctx, bot, ev)
}

// HandleTaskEvent 处理单条 task.task.update_user_access_v2 飞书任务智能体事件。
func (g *Gateway) HandleTaskEvent(ctx context.Context, bot BotConfig, ev TaskEvent) {
	latest, ok := g.botByID(bot.ID)
	if ok {
		bot = latest
	}
	if !bot.Enabled || !bot.TaskAgentEnabled() {
		return
	}
	tc, ok := g.taskClient()
	if !ok {
		return
	}
	if ev.EventID == "" || ev.TaskGUID == "" {
		return
	}
	if botAppID := g.botAppIDForTask(bot); botAppID != "" && ev.AppID != "" && ev.AppID != botAppID {
		log.Printf("lark task agent %s ignore event %s task=%s: app_id mismatch (%s != %s)", bot.Name, ev.EventID, ev.TaskGUID, ev.AppID, botAppID)
		return
	}
	kind := classifyTaskEventTypes(ev.EventTypes)
	if kind == "" {
		log.Printf("lark task agent %s ignore event %s task=%s types=%v exec=%s action=%s", bot.Name, ev.EventID, ev.TaskGUID, ev.EventTypes, ev.ExecutionID, ev.Action)
		return
	}

	// 受控 STOP 或删除到达时，立即取消正在进行的准备阶段网络 I/O（如慢附件下载），不让 STOP 排队苦等。
	if kind == "task_agent_stop" && ev.ExecutionID != "" {
		g.cancelTaskPrep(bot.ID, ev.TaskGUID, ev.ExecutionID)
	} else if kind == "task_deleted" {
		g.cancelTaskPrep(bot.ID, ev.TaskGUID, "")
	}

	if fresh, err := g.host.MarkEvent(bot.ID, "task_evt:"+ev.EventID); err != nil {
		log.Printf("lark task agent %s mark event %s error: %v", bot.Name, ev.EventID, err)
		g.setTaskWriteError(bot.ID, "task event store error")
		return
	} else if !fresh {
		return
	}

	switch kind {
	case "task_deleted":
		g.handleTaskDeleted(ctx, bot, ev.TaskGUID)
	case "task_agent_start":
		g.handleControlledStart(ctx, tc, bot, ev)
	case "task_agent_stop":
		g.handleControlledStop(ctx, tc, bot, ev)
	case "task_comment":
		g.handleTaskCommentEvent(ctx, tc, bot, ev)
	default:
		g.handleLegacyTaskDispatch(ctx, tc, bot, ev, kind)
	}
}

func (g *Gateway) handleTaskDeleted(ctx context.Context, bot BotConfig, taskGUID string) {
	ts, ok := g.taskRunStore()
	if !ok {
		return
	}
	unlock := g.lockTaskGUID(bot.ID, taskGUID)
	run, err := ts.GetTaskRun(bot.ID, taskGUID)
	if err != nil {
		unlock()
		return
	}
	oldExecID := run.CurrentExecID
	run.Generation++
	run.State = store.LarkTaskRunClosed
	run.PendingQuestionID = ""
	run.TurnFinished = true
	_ = g.saveTaskRun(run)
	if oldExecID != "" {
		g.invalidateActiveTaskExec(oldExecID)
	}
	unlock()

	if oldExecID != "" {
		_, _ = g.stopTaskExec(oldExecID, "Feishu task deleted")
	}
	_ = ctx
}

// handleControlledStart 处理飞书受控执行命令 task_agent_start（必须携带 execution_id 与 action=START）。
func (g *Gateway) handleControlledStart(ctx context.Context, tc TaskClient, bot BotConfig, ev TaskEvent) {
	if ev.ExecutionID == "" || ev.Action != "START" {
		log.Printf("lark task agent %s ignore invalid task_agent_start event=%s task=%s exec=%q action=%q",
			bot.Name, ev.EventID, ev.TaskGUID, ev.ExecutionID, ev.Action)
		return
	}

	// 第一阶段（持锁快检）：检查 STOP 先到、幂等决定、乱序保护。
	unlock := g.lockTaskGUID(bot.ID, ev.TaskGUID)
	cmd, hasCmd, cmdErr := g.getTaskCommand(bot.ID, ev.TaskGUID, ev.ExecutionID)
	if cmdErr != nil {
		unlock()
		log.Printf("lark task agent %s read command %s/%s: %v", bot.Name, ev.TaskGUID, ev.ExecutionID, cmdErr)
		g.setTaskWriteError(bot.ID, "read task command failed")
		return
	}
	if hasCmd && cmd.StopSeen {
		// 先见 STOP：不启动本轮，也不替其他实例报 REJECTED。
		unlock()
		log.Printf("lark task agent %s skip START task=%s exec=%s: stop already seen", bot.Name, ev.TaskGUID, ev.ExecutionID)
		return
	}
	if hasCmd && cmd.StartDecision != "" {
		needReport := !cmd.StartReported && cmd.SupersededBy == ""
		decision := cmd.StartDecision
		reason := cmd.StartReason
		unlock()
		if needReport {
			resCode := TaskCommandResultAccepted
			if decision == "rejected" {
				resCode = TaskCommandResultRejected
			}
			rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
			err := tc.ReportTaskCommandResult(rctx, bot.Profile, ev.TaskGUID, ev.ExecutionID, TaskCommandActionStart, resCode, reason)
			rcancel()
			if err == nil {
				cmd.StartReported = true
				_ = g.saveTaskCommand(cmd)
			} else {
				log.Printf("lark task agent %s replay START %s task=%s exec=%s: %v", bot.Name, decision, ev.TaskGUID, ev.ExecutionID, err)
				g.setTaskWriteError(bot.ID, sanitizeTaskErrorForUI(err))
			}
		}
		return
	}

	var prevRun store.LarkTaskRun
	hasPrevRun := false
	if ts, ok := g.taskRunStore(); ok {
		if r, rerr := ts.GetTaskRun(bot.ID, ev.TaskGUID); rerr == nil {
			prevRun = r
			hasPrevRun = true
		} else if !errors.Is(rerr, store.ErrNotFound) {
			unlock()
			log.Printf("lark task agent %s load run %s: %v", bot.Name, ev.TaskGUID, rerr)
			g.setTaskWriteError(bot.ID, "load task run failed")
			return
		}
	}
	if hasPrevRun && prevRun.ExecutionID != "" && prevRun.ExecutionID != ev.ExecutionID &&
		isOlderOrEqualControlledStart(ev.CreateTime, prevRun.ExecutionCreatedAt) {
		unlock()
		log.Printf("lark task agent %s ignore stale START task=%s exec=%s create=%s <= cur=%s(%s)",
			bot.Name, ev.TaskGUID, ev.ExecutionID, ev.CreateTime, prevRun.ExecutionCreatedAt, prevRun.ExecutionID)
		return
	}
	prevGen := prevRun.Generation
	unlock()

	// 第二阶段（锁外准备）：拉取任务、附件、子任务、评论与权限校验，支持被同任务 STOP 打断。
	prepCtx, prepCancel := context.WithTimeout(ctx, 90*time.Second)
	g.registerTaskPrepCancel(bot.ID, ev.TaskGUID, ev.ExecutionID, prepCancel)
	defer func() {
		g.clearTaskPrepCancel(bot.ID, ev.TaskGUID, ev.ExecutionID)
		prepCancel()
	}()

	rejectCandidate := func(reason string) {
		safeReason := sanitizeTaskFeedbackReason(reason)
		_ = g.saveTaskCommand(store.LarkTaskCommand{
			BotID:         bot.ID,
			TaskGUID:      ev.TaskGUID,
			ExecutionID:   ev.ExecutionID,
			CreatedAtMS:   ev.CreateTime,
			StartDecision: "rejected",
			StartReason:   safeReason,
		})
		rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
		err := tc.ReportTaskCommandResult(rctx, bot.Profile, ev.TaskGUID, ev.ExecutionID, TaskCommandActionStart, TaskCommandResultRejected, safeReason)
		rcancel()
		if err != nil {
			log.Printf("lark task agent %s report START REJECTED task=%s exec=%s: %v", bot.Name, ev.TaskGUID, ev.ExecutionID, err)
			g.setTaskWriteError(bot.ID, sanitizeTaskErrorForUI(err))
			return
		}
		_ = g.saveTaskCommand(store.LarkTaskCommand{
			BotID:         bot.ID,
			TaskGUID:      ev.TaskGUID,
			ExecutionID:   ev.ExecutionID,
			CreatedAtMS:   ev.CreateTime,
			StartDecision: "rejected",
			StartReason:   safeReason,
			StartReported: true,
		})
	}

	tctx, tcancel := context.WithTimeout(prepCtx, 20*time.Second)
	task, err := tc.GetTask(tctx, bot.Profile, ev.TaskGUID)
	tcancel()
	if err != nil {
		if prepCtx.Err() != nil {
			return
		}
		log.Printf("lark task agent %s get task %s for START %s: %v", bot.Name, ev.TaskGUID, ev.ExecutionID, err)
		rejectCandidate("Failed to load Feishu task details.")
		return
	}

	expectedAppID := firstNonEmpty(ev.AppID, g.botAppIDForTask(bot))
	if !taskHasAppAssignee(task, expectedAppID) {
		log.Printf("lark task agent %s reject START task=%s exec=%s: bot is not assignee", bot.Name, task.GUID, ev.ExecutionID)
		rejectCandidate("This Agent is no longer assigned to the task.")
		return
	}

	ownerOpenID := g.ownerOpenIDForBot(bot)
	creatorAllowed, isOwner := false, false
	if task.Creator.Type == "" || strings.EqualFold(task.Creator.Type, "user") {
		creatorAllowed, isOwner = bot.AllowsTaskUser(task.Creator.ID, ownerOpenID)
	}
	if !creatorAllowed {
		log.Printf("lark task agent %s reject START task=%s exec=%s: creator %s not allowed", bot.Name, task.GUID, ev.ExecutionID, task.Creator.ID)
		rejectCandidate("Permission denied: task creator is not authorized.")
		return
	}
	if !isOwner {
		if qerr := g.checkTaskExternalQuota(bot, task.Creator.ID); qerr != nil {
			rejectCandidate("Task rate or concurrency limit reached. Please try again later.")
			return
		}
	}

	subtasks, _ := func() ([]TaskDetail, error) {
		sctx, sc := context.WithTimeout(prepCtx, 10*time.Second)
		defer sc()
		return tc.ListTaskSubtasks(sctx, bot.Profile, task.GUID)
	}()
	comments, _ := func() ([]TaskComment, error) {
		cctx, cc := context.WithTimeout(prepCtx, 10*time.Second)
		defer cc()
		return tc.ListTaskComments(cctx, bot.Profile, task.GUID)
	}()
	attPaths, attNotes, attCleanup := g.downloadTaskAttachments(prepCtx, tc, bot.Profile, task.Attachments)
	if prepCtx.Err() != nil {
		attCleanup()
		return
	}

	// 第三阶段（持锁提交交接）：复查 STOP 与代际变化，决定取代旧执行并落库。
	unlock = g.lockTaskGUID(bot.ID, ev.TaskGUID)
	if latestBot, ok := g.botByID(bot.ID); ok {
		bot = latestBot
	}
	if !bot.Enabled || !bot.TaskAgentEnabled() {
		unlock()
		attCleanup()
		rejectCandidate("Feishu task agent is disabled.")
		return
	}
	if latestCmd, hasLatestCmd, _ := g.getTaskCommand(bot.ID, ev.TaskGUID, ev.ExecutionID); hasLatestCmd && latestCmd.StopSeen {
		unlock()
		attCleanup()
		return
	}
	if ts, ok := g.taskRunStore(); ok {
		if curRun, rerr := ts.GetTaskRun(bot.ID, ev.TaskGUID); rerr == nil {
			prevRun = curRun
			hasPrevRun = true
			if prevRun.ExecutionID != "" && prevRun.ExecutionID != ev.ExecutionID &&
				isOlderOrEqualControlledStart(ev.CreateTime, prevRun.ExecutionCreatedAt) {
				unlock()
				attCleanup()
				return
			}
			prevGen = prevRun.Generation
		}
	}

	effOwner := isOwner
	var prevOwn map[string]bool
	if hasPrevRun {
		if prevRun.Trust == store.TrustExternal {
			effOwner = false
		}
		if len(prevRun.OwnCommentIDs) > 0 {
			prevOwn = make(map[string]bool, len(prevRun.OwnCommentIDs))
			for _, cid := range prevRun.OwnCommentIDs {
				prevOwn[cid] = true
			}
		}
	}
	promptComments, extInComments := filterTaskPromptComments(comments, expectedAppID, prevOwn, bot, ownerOpenID)
	if extInComments {
		effOwner = false
	}

	// 若上一轮仍持有活跃执行，先使其内存跟踪失效并在锁外定向停工，防止双活并发污染。
	oldExecToStop := ""
	oldControlledExecID := ""
	if hasPrevRun && prevRun.CurrentExecID != "" && !prevRun.TurnFinished &&
		(prevRun.State == store.LarkTaskRunReceived || prevRun.State == store.LarkTaskRunRunning || prevRun.State == store.LarkTaskRunWaitingHuman) {
		oldExecToStop = prevRun.CurrentExecID
		oldControlledExecID = prevRun.ExecutionID
		g.invalidateActiveTaskExec(oldExecToStop)
	}
	unlock()

	if oldExecToStop != "" {
		stopRes, serr := g.stopTaskExec(oldExecToStop, "superseded by new Feishu execution")
		if serr != nil {
			attCleanup()
			log.Printf("lark task agent %s supersede stop old exec %s failed: %v", bot.Name, oldExecToStop, serr)
			rejectCandidate("Failed to stop previous execution cleanly.")
			return
		}
		_ = stopRes
		if oldControlledExecID != "" && oldControlledExecID != ev.ExecutionID {
			_ = g.saveTaskCommand(store.LarkTaskCommand{
				BotID:        bot.ID,
				TaskGUID:     ev.TaskGUID,
				ExecutionID:  oldControlledExecID,
				SupersededBy: ev.ExecutionID,
			})
		}
	}

	prompt := buildTaskDispatchPrompt(task, subtasks, promptComments, attNotes, "task_agent_start")
	effBot := bot.EffectiveForTask(effOwner)
	titleHint := firstNonEmpty(strings.TrimSpace(task.Summary), "Feishu Task "+shortTaskGUID(task.GUID))
	binding, err := g.host.EnsureDiscussion(effBot, TaskChatID(task.GUID), "task", titleHint, effOwner)
	if err != nil {
		attCleanup()
		log.Printf("lark task agent %s ensure discussion for %s: %v", bot.Name, task.GUID, err)
		rejectCandidate("Failed to prepare Posse discussion.")
		return
	}
	if !binding.IsOwner {
		effOwner = false
	}

	metaHeader := fmt.Sprintf("[Feishu Task %s | guid=%s | execution=%s | creator=%s]",
		firstNonEmpty(task.TaskID, shortTaskGUID(task.GUID)), task.GUID, ev.ExecutionID, task.Creator.ID)
	clientID := "lark-task-" + outputIdemKey(bot.ID, task.GUID, ev.ExecutionID)
	execID, err := g.enqueueTaskExecution(binding, clientID, prompt, metaHeader, attPaths, effOwner, task.Creator.ID, expectedAppID, "")
	if err != nil {
		attCleanup()
		log.Printf("lark task agent %s enqueue task %s exec=%s: %v", bot.Name, task.GUID, ev.ExecutionID, err)
		rejectCandidate("Failed to enqueue Posse execution.")
		return
	}
	// attPaths 已被 Host 拷贝进讨论附件目录，清理剩余临时目录。
	attCleanup()

	nextGen := prevGen + 1
	if nextGen <= 0 {
		nextGen = 1
	}
	newRun := store.LarkTaskRun{
		BotID:              bot.ID,
		TaskGUID:           task.GUID,
		DiscussionKey:      binding.DiscussionKey,
		CreatorOpenID:      task.Creator.ID,
		Trust:              trustString(effOwner),
		State:              store.LarkTaskRunRunning,
		CurrentExecID:      execID,
		LastCommentID:      firstNonEmpty(latestCommentID(comments), prevRun.LastCommentID),
		OwnCommentIDs:      append([]string(nil), prevRun.OwnCommentIDs...),
		Generation:         nextGen,
		AppID:              expectedAppID,
		ExecutionID:        ev.ExecutionID,
		ExecutionCreatedAt: ev.CreateTime,
		StartAccepted:      false,
		StopRequested:      false,
		ReportedExecState:  "",
		ResultApplied:      false,
	}

	unlock = g.lockTaskGUID(bot.ID, ev.TaskGUID)
	// 解锁窗口期间可能已到达同执行 STOP、被新 START 取代或关闭了任务智能体，提交前必须复查。
	if latestBot, ok := g.botByID(bot.ID); ok {
		bot = latestBot
	}
	if !bot.Enabled || !bot.TaskAgentEnabled() {
		unlock()
		_, _ = g.stopTaskExec(execID, "task agent disabled before start commit")
		rejectCandidate("Feishu task agent is disabled.")
		return
	}
	if latestCmd, hasLatestCmd, _ := g.getTaskCommand(bot.ID, ev.TaskGUID, ev.ExecutionID); hasLatestCmd && (latestCmd.StopSeen || latestCmd.SupersededBy != "") {
		unlock()
		log.Printf("lark task agent %s abort START commit due to concurrent STOP/supersede task=%s exec=%s", bot.Name, task.GUID, ev.ExecutionID)
		_, _ = g.stopTaskExec(execID, "stopped before start commit")
		return
	}
	expectedCAS := prevGen
	if !hasPrevRun {
		expectedCAS = 0
	}
	if err := g.saveTaskRunCAS(newRun, expectedCAS); err != nil {
		// 若并发被更新的 START 取代，立刻停掉刚排队的孤儿 execID。
		unlock()
		log.Printf("lark task agent %s CAS conflict saving START task=%s exec=%s: %v", bot.Name, task.GUID, ev.ExecutionID, err)
		_, _ = g.stopTaskExec(execID, "superseded before commit")
		return
	}
	_ = g.saveTaskCommand(store.LarkTaskCommand{
		BotID:         bot.ID,
		TaskGUID:      task.GUID,
		ExecutionID:   ev.ExecutionID,
		CreatedAtMS:   ev.CreateTime,
		StartDecision: "accepted",
	})
	g.registerActiveTaskExec(bot, newRun, execID, !effOwner)
	unlock()

	log.Printf("lark task agent %s dispatched controlled task=%s execution_id=%s exec=%s gen=%d",
		bot.Name, task.GUID, ev.ExecutionID, execID, nextGen)

	// 第四阶段（锁外回执）：按受控协议回报 START ACCEPTED → RUNNING → 进度文案（受控模式不发刷屏接单评论）。
	g.reportControlledStartProgress(ctx, tc, bot, newRun)
}

func (g *Gateway) reportControlledStartProgress(ctx context.Context, tc TaskClient, bot BotConfig, run store.LarkTaskRun) {
	if run.ExecutionID == "" {
		return
	}
	// 先上报 START ACCEPTED
	rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
	err := tc.ReportTaskCommandResult(rctx, bot.Profile, run.TaskGUID, run.ExecutionID, TaskCommandActionStart, TaskCommandResultAccepted, "")
	rcancel()
	if err != nil {
		log.Printf("lark task agent %s report START ACCEPTED task=%s exec=%s: %v", bot.Name, run.TaskGUID, run.ExecutionID, err)
		g.recordTaskWriteFailure(bot.ID, run.TaskGUID, run.Generation, err)
		return
	}
	_ = g.saveTaskCommand(store.LarkTaskCommand{
		BotID:         bot.ID,
		TaskGUID:      run.TaskGUID,
		ExecutionID:   run.ExecutionID,
		StartDecision: "accepted",
		StartReported: true,
	})

	// 持锁校验当前代际仍有效后再推进 RUNNING
	unlock := g.lockTaskGUID(bot.ID, run.TaskGUID)
	cur, ok := g.loadCurrentTaskRun(bot.ID, run.TaskGUID)
	if !ok || cur.Generation != run.Generation || cur.ExecutionID != run.ExecutionID {
		unlock()
		return
	}
	cur.StartAccepted = true
	if cur.StopRequested || isTerminalTaskRunState(cur.State) {
		_ = g.saveTaskRunCAS(cur, cur.Generation)
		unlock()
		return
	}
	_ = g.saveTaskRunCAS(cur, cur.Generation)
	unlock()

	// 若本地执行此时已被 held/终结，不虚报 RUNNING；否则推进 RUNNING 并补展示进度文案。
	if snap, exists, serr := g.snapshotTaskExec(run.CurrentExecID); serr == nil && exists {
		if snap.State == store.ExecHeld || !isActiveOrQueuedExecState(snap.State) {
			return
		}
	}

	sctx, scancel := context.WithTimeout(ctx, 15*time.Second)
	err = tc.ReportTaskExecutionState(sctx, bot.Profile, run.TaskGUID, run.ExecutionID, TaskExecStateRunning, "")
	scancel()
	if err != nil {
		log.Printf("lark task agent %s report RUNNING task=%s exec=%s: %v", bot.Name, run.TaskGUID, run.ExecutionID, err)
		g.recordTaskWriteFailure(bot.ID, run.TaskGUID, run.Generation, err)
		return
	}

	unlock = g.lockTaskGUID(bot.ID, run.TaskGUID)
	cur, ok = g.loadCurrentTaskRun(bot.ID, run.TaskGUID)
	if !ok || cur.Generation != run.Generation || cur.ExecutionID != run.ExecutionID || cur.StopRequested || isTerminalTaskRunState(cur.State) {
		unlock()
		return
	}
	cur.ReportedExecState = TaskExecStateName(TaskExecStateRunning)
	cur.LastWriteError = ""
	cur.WriteRetryCount = 0
	cur.NextRetryAt = time.Time{}
	_ = g.saveTaskRunCAS(cur, cur.Generation)
	unlock()

	// 兼容展示进度文案（尽力而为，不改 agent_task_status）。
	pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
	_ = tc.PatchTaskProgress(pctx, bot.Profile, run.TaskGUID, tr("In progress"), writeCtxForRun(cur))
	pcancel()
}

// handleControlledStop 处理飞书受控执行命令 task_agent_stop（必须携带 execution_id 与 action=STOP）。
func (g *Gateway) handleControlledStop(ctx context.Context, tc TaskClient, bot BotConfig, ev TaskEvent) {
	if ev.ExecutionID == "" || ev.Action != "STOP" {
		log.Printf("lark task agent %s ignore invalid task_agent_stop event=%s task=%s exec=%q action=%q",
			bot.Name, ev.EventID, ev.TaskGUID, ev.ExecutionID, ev.Action)
		return
	}

	// 仅由 STOP 路径写入 stop_seen=true，START 永远只读此字段。
	_ = g.saveTaskCommand(store.LarkTaskCommand{
		BotID:       bot.ID,
		TaskGUID:    ev.TaskGUID,
		ExecutionID: ev.ExecutionID,
		StopSeen:    true,
	})

	unlock := g.lockTaskGUID(bot.ID, ev.TaskGUID)
	run, ok := g.loadCurrentTaskRun(bot.ID, ev.TaskGUID)
	if !ok || run.ExecutionID != ev.ExecutionID {
		// 不归本机当前执行所有：保留 stop_seen 防延迟 START，不替其他实例回报。
		unlock()
		return
	}
	if run.ConfirmedTerminalState != "" {
		termStateName := run.ConfirmedTerminalState
		termReason := run.LastError
		unlock()
		if code, valid := TaskExecStateCode(termStateName); valid {
			rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
			_ = tc.ReportTaskExecutionState(rctx, bot.Profile, run.TaskGUID, run.ExecutionID, code, sanitizeTaskFeedbackReason(termReason))
			rcancel()
		}
		return
	}

	// 情况 A：处于 need_help 终态暂停（本地已无活跃 X），直接确认 STOP ACCEPTED + STOPPED。
	if run.State == store.LarkTaskRunWaitingHuman && run.TurnFinished {
		run.StopRequested = true
		run.DecidedTerminalState = TaskExecStateName(TaskExecStateStopped)
		_ = g.saveTaskRunCAS(run, run.Generation)
		unlock()
		g.finalizeControlledStop(ctx, tc, bot, run)
		return
	}

	targetExecID := run.CurrentExecID
	targetGen := run.Generation
	prevPendingQ := run.PendingQuestionID
	prevDecided := run.DecidedTerminalState
	prevStopReq := run.StopRequested
	if targetExecID != "" {
		g.invalidateActiveTaskExec(targetExecID)
	}
	// 先在锁内提交 StopRequested=true 再调外部 stopTaskExec，防止同步或并发重入的 onTaskExecFinished 读到旧态越权回写。
	run.StopRequested = true
	run.PendingQuestionID = ""
	run.DecidedTerminalState = TaskExecStateName(TaskExecStateStopped)
	_ = g.saveTaskRunCAS(run, run.Generation)
	unlock()

	rollbackStopRequested := func() (alreadyConfirmed bool) {
		unlock = g.lockTaskGUID(bot.ID, ev.TaskGUID)
		if cur, ok := g.loadCurrentTaskRun(bot.ID, ev.TaskGUID); ok && cur.Generation == targetGen && cur.ExecutionID == ev.ExecutionID {
			if cur.ConfirmedTerminalState != "" {
				alreadyConfirmed = true
			} else {
				cur.StopRequested = prevStopReq
				cur.PendingQuestionID = prevPendingQ
				cur.DecidedTerminalState = prevDecided
				_ = g.saveTaskRunCAS(cur, cur.Generation)
			}
		}
		unlock()
		return alreadyConfirmed
	}

	// 情况 B：先按指定 execID 条件停止本地执行（锁外执行，避免交接门禁或终端关闭阻塞）。
	if targetExecID != "" {
		stopRes, serr := g.stopTaskExec(targetExecID, "stopped by Feishu task command")
		if serr != nil {
			if rollbackStopRequested() {
				return
			}
			log.Printf("lark task agent %s STOP failed task=%s exec=%s: %v", bot.Name, run.TaskGUID, run.ExecutionID, serr)
			safeReason := sanitizeTaskFeedbackReason(serr.Error())
			rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
			_ = tc.ReportTaskCommandResult(rctx, bot.Profile, run.TaskGUID, run.ExecutionID, TaskCommandActionStop, TaskCommandResultRejected, safeReason)
			rcancel()
			_ = g.saveTaskCommand(store.LarkTaskCommand{
				BotID:        bot.ID,
				TaskGUID:     run.TaskGUID,
				ExecutionID:  run.ExecutionID,
				StopSeen:     true,
				StopDecision: "rejected",
				StopReason:   safeReason,
			})
			return
		}
		if stopRes.Outcome == store.TaskStopAlreadySettled {
			if rollbackStopRequested() {
				return
			}
			// 在发送取消期间本地执行已自然结束，按受控协议拒绝本次 STOP，让自然终态收敛。
			rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
			_ = tc.ReportTaskCommandResult(rctx, bot.Profile, run.TaskGUID, run.ExecutionID, TaskCommandActionStop, TaskCommandResultRejected, "execution already finished")
			rcancel()
			_ = g.saveTaskCommand(store.LarkTaskCommand{
				BotID:        bot.ID,
				TaskGUID:     run.TaskGUID,
				ExecutionID:  run.ExecutionID,
				StopSeen:     true,
				StopDecision: "rejected",
				StopReason:   "execution already finished",
				StopReported: true,
			})
			return
		}
	}

	unlock = g.lockTaskGUID(bot.ID, ev.TaskGUID)
	cur, ok := g.loadCurrentTaskRun(bot.ID, ev.TaskGUID)
	if !ok || cur.Generation != targetGen || cur.ExecutionID != ev.ExecutionID {
		unlock()
		return
	}
	if cur.ConfirmedTerminalState != "" {
		unlock()
		return
	}
	cur.StopRequested = true
	cur.PendingQuestionID = ""
	cur.TurnFinished = true
	cur.DecidedTerminalState = TaskExecStateName(TaskExecStateStopped)
	_ = g.saveTaskRunCAS(cur, cur.Generation)
	unlock()

	g.finalizeControlledStop(ctx, tc, bot, cur)
}

func (g *Gateway) finalizeControlledStop(ctx context.Context, tc TaskClient, bot BotConfig, run store.LarkTaskRun) {
	rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
	err := tc.ReportTaskCommandResult(rctx, bot.Profile, run.TaskGUID, run.ExecutionID, TaskCommandActionStop, TaskCommandResultAccepted, "")
	rcancel()
	if err != nil {
		log.Printf("lark task agent %s report STOP ACCEPTED task=%s exec=%s: %v", bot.Name, run.TaskGUID, run.ExecutionID, err)
		g.recordTaskWriteFailure(bot.ID, run.TaskGUID, run.Generation, err)
		return
	}
	_ = g.saveTaskCommand(store.LarkTaskCommand{
		BotID:        bot.ID,
		TaskGUID:     run.TaskGUID,
		ExecutionID:  run.ExecutionID,
		StopSeen:     true,
		StopDecision: "accepted",
		StopReported: true,
	})

	sctx, scancel := context.WithTimeout(ctx, 15*time.Second)
	err = tc.ReportTaskExecutionState(sctx, bot.Profile, run.TaskGUID, run.ExecutionID, TaskExecStateStopped, "")
	scancel()
	if err != nil {
		log.Printf("lark task agent %s report STOPPED task=%s exec=%s: %v", bot.Name, run.TaskGUID, run.ExecutionID, err)
		g.recordTaskWriteFailure(bot.ID, run.TaskGUID, run.Generation, err)
		return
	}

	unlock := g.lockTaskGUID(bot.ID, run.TaskGUID)
	cur, ok := g.loadCurrentTaskRun(bot.ID, run.TaskGUID)
	if ok && cur.Generation == run.Generation && cur.ExecutionID == run.ExecutionID {
		cur.State = store.LarkTaskRunStopped
		cur.ReportedExecState = TaskExecStateName(TaskExecStateStopped)
		cur.ConfirmedTerminalState = TaskExecStateName(TaskExecStateStopped)
		cur.ResultApplied = true
		cur.LastWriteError = ""
		cur.WriteRetryCount = 0
		cur.NextRetryAt = time.Time{}
		_ = g.saveTaskRunCAS(cur, cur.Generation)
	}
	unlock()

	_ = g.saveTaskCommand(store.LarkTaskCommand{
		BotID:            bot.ID,
		TaskGUID:         run.TaskGUID,
		ExecutionID:      run.ExecutionID,
		StopSeen:         true,
		StopDecision:     "accepted",
		StopReported:     true,
		TerminalState:    TaskExecStateName(TaskExecStateStopped),
		TerminalReported: true,
	})
	g.setTaskWriteError(bot.ID, "")
}

// handleLegacyTaskDispatch 处理传统非受控任务事件（task_create / task_reminder_fire / task_assignees_update）。
// 凡任务已存在受控执行记录（ExecutionID != ""），一律忽略传统入口，防止绕过受控命令写空 execution_id。
func (g *Gateway) handleLegacyTaskDispatch(ctx context.Context, tc TaskClient, bot BotConfig, ev TaskEvent, kind string) {
	unlock := g.lockTaskGUID(bot.ID, ev.TaskGUID)
	defer unlock()

	var prevRun store.LarkTaskRun
	hasPrevRun := false
	if ts, ok := g.taskRunStore(); ok {
		if r, rerr := ts.GetTaskRun(bot.ID, ev.TaskGUID); rerr == nil {
			prevRun = r
			hasPrevRun = true
		}
	}
	// 受控任务归属一经建立，传统入口不得再接管或回退。
	if hasPrevRun && prevRun.ExecutionID != "" {
		return
	}
	if kind == "task_assignees_update" && hasPrevRun {
		return
	}

	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	task, err := tc.GetTask(tctx, bot.Profile, ev.TaskGUID)
	cancel()
	if err != nil {
		log.Printf("lark task agent %s get task %s: %v", bot.Name, ev.TaskGUID, err)
		return
	}
	if strings.TrimSpace(task.ParentTaskGUID) != "" || strings.EqualFold(task.Status, "done") {
		return
	}
	if kind != "task_reminder_fire" && (len(task.Reminders) > 0 || strings.TrimSpace(task.RepeatRule) != "") {
		return
	}
	expectedAppID := firstNonEmpty(ev.AppID, g.botAppIDForTask(bot))
	if kind == "task_assignees_update" {
		if !taskHasAppAssignee(task, expectedAppID) {
			log.Printf("lark task agent %s skip %s task=%s: bot is not assignee", bot.Name, kind, task.GUID)
			return
		}
		if task.AgentTaskStatus >= TaskAgentStatusInProgress {
			return
		}
	}

	ownerOpenID := g.ownerOpenIDForBot(bot)
	allowed, isOwner := false, false
	if task.Creator.Type == "" || strings.EqualFold(task.Creator.Type, "user") {
		allowed, isOwner = bot.AllowsTaskUser(task.Creator.ID, ownerOpenID)
	}
	if !allowed {
		g.commentTaskDeniedOnce(ctx, tc, bot, task.GUID, task.Creator.ID, TaskWriteContext{})
		return
	}
	if !isOwner {
		if err := g.checkTaskExternalQuota(bot, task.Creator.ID); err != nil {
			g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Task rate or concurrency limit reached. Please try again later."), TaskWriteContext{})
			return
		}
	}
	if kind != "task_reminder_fire" {
		if fresh, err := g.host.MarkEvent(bot.ID, "task_create:"+ev.TaskGUID); err == nil && !fresh {
			return
		}
	}
	log.Printf("lark task agent %s dispatch legacy task=%s kind=%s types=%v status=%d", bot.Name, task.GUID, kind, ev.EventTypes, task.AgentTaskStatus)

	subtasks, _ := func() ([]TaskDetail, error) {
		sctx, sc := context.WithTimeout(ctx, 10*time.Second)
		defer sc()
		return tc.ListTaskSubtasks(sctx, bot.Profile, task.GUID)
	}()
	comments, _ := func() ([]TaskComment, error) {
		cctx, cc := context.WithTimeout(ctx, 10*time.Second)
		defer cc()
		return tc.ListTaskComments(cctx, bot.Profile, task.GUID)
	}()
	attPaths, attNotes, attCleanup := g.downloadTaskAttachments(ctx, tc, bot.Profile, task.Attachments)
	defer attCleanup()

	effOwner := isOwner
	var prevOwn map[string]bool
	if hasPrevRun {
		if prevRun.Trust == store.TrustExternal {
			effOwner = false
		}
		if len(prevRun.OwnCommentIDs) > 0 {
			prevOwn = make(map[string]bool, len(prevRun.OwnCommentIDs))
			for _, cid := range prevRun.OwnCommentIDs {
				prevOwn[cid] = true
			}
		}
	}
	promptComments, extInComments := filterTaskPromptComments(comments, expectedAppID, prevOwn, bot, ownerOpenID)
	if extInComments {
		effOwner = false
	}

	prompt := buildTaskDispatchPrompt(task, subtasks, promptComments, attNotes, kind)
	effBot := bot.EffectiveForTask(effOwner)
	titleHint := firstNonEmpty(strings.TrimSpace(task.Summary), "Feishu Task "+shortTaskGUID(task.GUID))
	binding, err := g.host.EnsureDiscussion(effBot, TaskChatID(task.GUID), "task", titleHint, effOwner)
	if err != nil {
		log.Printf("lark task agent %s ensure discussion for %s: %v", bot.Name, task.GUID, err)
		g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Failed to create Posse discussion for task: ")+sanitizeTaskFeedbackReason(err.Error()), TaskWriteContext{})
		return
	}
	if !binding.IsOwner {
		effOwner = false
	}

	metaHeader := fmt.Sprintf("[Feishu Task %s | guid=%s | creator=%s]", firstNonEmpty(task.TaskID, shortTaskGUID(task.GUID)), task.GUID, task.Creator.ID)
	clientID := "lark-task-legacy-" + outputIdemKey(bot.ID, task.GUID, ev.EventID)
	execID, err := g.enqueueTaskExecution(binding, clientID, prompt, metaHeader, attPaths, effOwner, task.Creator.ID, expectedAppID, "")
	if err != nil {
		log.Printf("lark task agent %s post message for %s: %v", bot.Name, task.GUID, err)
		g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Failed to dispatch Posse task execution: ")+sanitizeTaskFeedbackReason(err.Error()), TaskWriteContext{})
		return
	}

	nextGen := prevRun.Generation + 1
	if nextGen <= 0 {
		nextGen = 1
	}
	run := store.LarkTaskRun{
		BotID:         bot.ID,
		TaskGUID:      task.GUID,
		DiscussionKey: binding.DiscussionKey,
		CreatorOpenID: task.Creator.ID,
		Trust:         trustString(effOwner),
		State:         store.LarkTaskRunRunning,
		CurrentExecID: execID,
		LastCommentID: latestCommentID(comments),
		OwnCommentIDs: append([]string(nil), prevRun.OwnCommentIDs...),
		Generation:    nextGen,
		AppID:         expectedAppID,
		ResultApplied: false,
	}
	if bot.TaskAgent != nil && bot.TaskAgent.AckComment {
		if cid := g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Task received. Handing off to Posse Agent."), TaskWriteContext{}); cid != "" {
			run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
		}
	}
	_ = g.saveTaskRun(run)
	g.patchLegacyTaskStatusBestEffort(ctx, tc, bot.Profile, task.GUID, TaskAgentStatusInProgress, tr("In progress"))
	if execID != "" {
		g.registerActiveTaskExec(bot, run, execID, !effOwner)
	}
}

func (g *Gateway) handleTaskCommentEvent(ctx context.Context, tc TaskClient, bot BotConfig, ev TaskEvent) {
	unlock := g.lockTaskGUID(bot.ID, ev.TaskGUID)
	defer unlock()

	var run store.LarkTaskRun
	hasRun := false
	if ts, ok := g.taskRunStore(); ok {
		if r, rerr := ts.GetTaskRun(bot.ID, ev.TaskGUID); rerr == nil {
			run = r
			hasRun = true
		}
	}
	isControlled := hasRun && run.ExecutionID != ""
	// 受控任务若已停止、已关闭或已进入终态，普通评论不再绕过受控命令重启。
	if isControlled {
		if run.StopRequested || run.ConfirmedTerminalState != "" || isTerminalTaskRunState(run.State) {
			return
		}
	}

	ownSet := map[string]bool{}
	for _, id := range run.OwnCommentIDs {
		ownSet[id] = true
	}

	// 精确解析目标评论：若事件显式携带 comment_id，必须命中该评论，禁止未命中时乱捡历史旧评论。
	var target *TaskComment
	if ev.CommentID != "" {
		gctx, gcancel := context.WithTimeout(ctx, 10*time.Second)
		c, cerr := tc.GetTaskComment(gctx, bot.Profile, ev.CommentID)
		gcancel()
		if cerr == nil && c.ID != "" {
			target = &c
		} else {
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			comments, lerr := tc.ListTaskComments(cctx, bot.Profile, ev.TaskGUID)
			cancel()
			if lerr != nil {
				log.Printf("lark task agent %s list comments %s: %v", bot.Name, ev.TaskGUID, lerr)
				return
			}
			for i := range comments {
				if comments[i].ID == ev.CommentID {
					target = &comments[i]
					break
				}
			}
		}
		if target == nil {
			return
		}
	} else {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		comments, err := tc.ListTaskComments(cctx, bot.Profile, ev.TaskGUID)
		cancel()
		if err != nil {
			log.Printf("lark task agent %s list comments %s: %v", bot.Name, ev.TaskGUID, err)
			return
		}
		if len(comments) == 0 {
			return
		}
		sort.SliceStable(comments, func(i, j int) bool {
			return comments[i].CreatedAt < comments[j].CreatedAt
		})
		for i := len(comments) - 1; i >= 0; i-- {
			c := comments[i]
			if c.ID == "" || strings.TrimSpace(c.Content) == "" {
				continue
			}
			if hasRun && c.ID == run.LastCommentID {
				break
			}
			if strings.EqualFold(c.Creator.Type, "app") || ownSet[c.ID] {
				continue
			}
			target = &comments[i]
			break
		}
	}
	if target == nil || strings.TrimSpace(target.Content) == "" {
		return
	}
	if strings.EqualFold(target.Creator.Type, "app") || ownSet[target.ID] {
		return
	}
	if fresh, err := g.host.MarkEvent(bot.ID, "task_comment:"+ev.TaskGUID+":"+target.ID); err != nil || !fresh {
		return
	}

	wctx := writeCtxForRun(run)
	ownerOpenID := g.ownerOpenIDForBot(bot)
	allowed, isOwner := false, false
	if target.Creator.Type == "" || strings.EqualFold(target.Creator.Type, "user") {
		allowed, isOwner = bot.AllowsTaskUser(target.Creator.ID, ownerOpenID)
	}
	if !allowed {
		g.commentTaskDeniedOnce(ctx, tc, bot, ev.TaskGUID, target.Creator.ID, wctx)
		return
	}
	if !isOwner {
		if err := g.checkTaskExternalQuota(bot, target.Creator.ID); err != nil {
			g.postTaskNoticeComment(ctx, tc, bot, ev.TaskGUID, tr("Task rate or concurrency limit reached. Please try again later."), wctx)
			return
		}
	}

	tctx, tcancel := context.WithTimeout(ctx, 15*time.Second)
	task, err := tc.GetTask(tctx, bot.Profile, ev.TaskGUID)
	tcancel()
	if err != nil {
		log.Printf("lark task agent %s get task %s on comment: %v", bot.Name, ev.TaskGUID, err)
		return
	}
	if isControlled {
		// 受控任务只允许在暂停（BLOCKED / waiting_human）状态下接人类评论续跑。
		if run.State != store.LarkTaskRunWaitingHuman && task.AgentTaskStatus != TaskAgentStatusWaitingHuman {
			return
		}
		if task.AgentTaskStatus != TaskAgentStatusWaitingHuman && run.State != store.LarkTaskRunWaitingHuman {
			return
		}
	} else if task.AgentTaskStatus < TaskAgentStatusPending || task.AgentTaskStatus > TaskAgentStatusCompleted {
		return
	}

	// 场景 1：当前任务挂起等待 worker 提问（posse task ask）的回答 -> 精准调用 AnswerQuestion 续跑原 exec。
	if hasRun && run.State == store.LarkTaskRunWaitingHuman && !run.TurnFinished && run.PendingQuestionID != "" {
		// 主人高权限任务挂起等待人工答复时，按挂起提问所属执行的真实信任级 fail-closed 拦截所有外部评论。
		if !isOwner {
			qSnap, qok := g.host.QuestionSnapshot(run.PendingQuestionID)
			eSnap, eok := g.host.ExecutionSnapshot(qSnap.Execution)
			if run.Trust == store.TrustOwner || !qok || qSnap.Execution == "" || !eok || !eSnap.IsExternal {
				if cid := g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Only the Posse owner can reply to this pending question."), wctx); cid != "" {
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.LastCommentID = target.ID
				_ = g.saveTaskRun(run)
				return
			}
		}
		qID := run.PendingQuestionID
		expectedQCommentID := run.QuestionCommentID
		if mapped := run.QuestionComments[qID]; mapped != "" {
			expectedQCommentID = mapped
		}
		isReplyToQuestion := expectedQCommentID == "" || target.ReplyToCommentID == "" || target.ReplyToCommentID == expectedQCommentID
		if isReplyToQuestion {
			if aerr := g.host.AnswerQuestion(qID, strings.TrimSpace(target.Content)); aerr == nil {
				run.PendingQuestionID = ""
				run.LastCommentID = target.ID
				// 核查该 X 是否仍有其他挂起问题：只有全部问题已解才恢复 RUNNING。
				stillWaiting := false
				if snap, exists, serr := g.snapshotTaskExec(run.CurrentExecID); serr == nil && exists && snap.State == store.ExecWaiting {
					stillWaiting = true
				}
				if !stillWaiting {
					run.PauseSeq++
					run.State = store.LarkTaskRunRunning
					run.ReportedExecState = ""
				}
				_ = g.saveTaskRun(run)
				if !stillWaiting {
					if isControlled {
						g.reportControlledRunningAfterResume(ctx, tc, bot, run)
					} else {
						g.patchLegacyTaskStatusBestEffort(ctx, tc, bot.Profile, task.GUID, TaskAgentStatusInProgress, tr("In progress"))
					}
				}
				return
			}
			// 受控模式下答题失败不得绕回另开新执行，避免破坏同轮挂起状态。
			if isControlled {
				log.Printf("lark task agent %s answer controlled question %s failed; not falling back to new post", bot.Name, qID)
				return
			}
		} else if isControlled {
			// 回复了不相关的评论，不解挂当前问题。
			return
		}
	}

	// 受控模式下若上一轮仍在运行中（未暂停），不叠加第二轮续跑。
	if isControlled && !run.TurnFinished && run.State == store.LarkTaskRunRunning {
		return
	}

	// 场景 2：need_help 终态待确认回复，或传统任务运行中/完成后的普通追问 -> 进入同一 Discussion 续跑。
	effOwner := isOwner && (!hasRun || run.Trust != store.TrustExternal)
	effBot := bot.EffectiveForTask(effOwner)
	titleHint := firstNonEmpty(task.Summary, "Feishu Task "+shortTaskGUID(task.GUID))
	binding, err := g.host.EnsureDiscussion(effBot, TaskChatID(task.GUID), "task", titleHint, effOwner)
	if err != nil {
		log.Printf("lark task agent %s ensure discussion on comment %s: %v", bot.Name, task.GUID, err)
		return
	}
	if !binding.IsOwner {
		effOwner = false
	}

	expectedAppID := firstNonEmpty(ev.AppID, run.AppID, g.botAppIDForTask(bot))
	body := fmt.Sprintf("New Feishu task comment (Task: %s):\n%s", titleHint, strings.TrimSpace(target.Content))
	metaHeader := fmt.Sprintf("[Feishu Task Comment %s | guid=%s | comment=%s]", firstNonEmpty(task.TaskID, shortTaskGUID(task.GUID)), task.GUID, target.ID)
	clientID := "lark-task-reply-" + outputIdemKey(bot.ID, task.GUID, target.ID)
	execID, err := g.enqueueTaskExecution(binding, clientID, body, metaHeader, nil, effOwner, target.Creator.ID, expectedAppID, "")
	if err != nil {
		log.Printf("lark task agent %s post comment followup %s: %v", bot.Name, task.GUID, err)
		if !isControlled {
			g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Failed to dispatch follow-up comment: ")+sanitizeTaskFeedbackReason(err.Error()), wctx)
		}
		return
	}

	if !hasRun {
		run = store.LarkTaskRun{
			BotID:         bot.ID,
			TaskGUID:      task.GUID,
			DiscussionKey: binding.DiscussionKey,
			CreatorOpenID: firstNonEmpty(task.Creator.ID, target.Creator.ID),
			Trust:         trustString(effOwner),
			Generation:    1,
			AppID:         expectedAppID,
		}
	} else {
		run.Trust = trustString(effOwner)
		run.Generation++
	}
	run.DiscussionKey = binding.DiscussionKey
	run.State = store.LarkTaskRunRunning
	run.PendingQuestionID = ""
	run.PendingQuestionText = ""
	run.TurnFinished = false
	run.PauseSeq++
	run.LastCommentID = target.ID
	run.CurrentExecID = execID
	run.ResultApplied = false
	run.ReportedExecState = ""
	run.DecidedTerminalState = ""
	run.ConfirmedTerminalState = ""
	_ = g.saveTaskRun(run)

	if isControlled {
		g.reportControlledRunningAfterResume(ctx, tc, bot, run)
	} else {
		g.patchLegacyTaskStatusBestEffort(ctx, tc, bot.Profile, task.GUID, TaskAgentStatusInProgress, tr("In progress"))
	}
	if execID != "" {
		g.registerActiveTaskExec(bot, run, execID, !effOwner)
	}
}

func (g *Gateway) reportControlledRunningAfterResume(ctx context.Context, tc TaskClient, bot BotConfig, run store.LarkTaskRun) {
	if run.ExecutionID == "" {
		return
	}
	rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
	err := tc.ReportTaskExecutionState(rctx, bot.Profile, run.TaskGUID, run.ExecutionID, TaskExecStateRunning, "")
	rcancel()
	if err != nil {
		log.Printf("lark task agent %s report resumed RUNNING task=%s exec=%s: %v", bot.Name, run.TaskGUID, run.ExecutionID, err)
		g.setTaskWriteError(bot.ID, sanitizeTaskErrorForUI(err))
		return
	}
	run.ReportedExecState = TaskExecStateName(TaskExecStateRunning)
	run.LastWriteError = ""
	_ = g.saveTaskRun(run)
	pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
	_ = tc.PatchTaskProgress(pctx, bot.Profile, run.TaskGUID, tr("In progress"), writeCtxForRun(run))
	pcancel()
}

func (g *Gateway) onTaskQuestion(discKey, execID, questionID, agentName, question string, choices []string, multi bool, binding store.LarkBinding, bot BotConfig) {
	tc, ok := g.taskClient()
	if !ok {
		return
	}
	taskGUID, ok := ParseTaskChatID(binding.ChatID)
	if !ok {
		return
	}

	// 持锁校验代际与归属后再决定是否写飞书；网络写入放到锁外执行。
	unlock := g.lockTaskGUID(bot.ID, taskGUID)
	run, hasRun := g.loadCurrentTaskRun(bot.ID, taskGUID)
	if !hasRun {
		// 仅允许兼容传统无预建记录场景；有记录时严格核对 execID 与状态。
		run = store.LarkTaskRun{
			BotID:         bot.ID,
			TaskGUID:      taskGUID,
			DiscussionKey: discKey,
			Trust:         trustString(binding.IsOwner),
			State:         store.LarkTaskRunRunning,
			CurrentExecID: execID,
			Generation:    1,
		}
	} else {
		if run.State == store.LarkTaskRunClosed || run.StopRequested || run.ConfirmedTerminalState != "" {
			unlock()
			return
		}
		if run.ExecutionID != "" && run.CurrentExecID != "" && execID != "" && run.CurrentExecID != execID {
			unlock()
			return
		}
	}
	// 如果该问题在通知到达前已经被桌面/手机端回答，不再向飞书发过期提问。
	if qSnap, qok := g.host.QuestionSnapshot(questionID); qok && strings.TrimSpace(qSnap.Answer) != "" {
		unlock()
		return
	}
	wctx := writeCtxForRun(run)
	gen := run.Generation
	isControlled := run.ExecutionID != ""
	unlock()

	var b strings.Builder
	b.WriteString(tr("Confirmation required:") + "\n")
	b.WriteString(redactTaskSensitiveText(strings.TrimSpace(question)))
	if len(choices) > 0 {
		b.WriteString("\n\n" + tr("Options:"))
		for i, ch := range choices {
			fmt.Fprintf(&b, "\n%d. %s", i+1, redactTaskSensitiveText(strings.TrimSpace(ch)))
		}
		if multi {
			b.WriteString("\n(" + tr("Multiple selections allowed; reply with a comment on this task") + ")")
		} else {
			b.WriteString("\n(" + tr("Reply with a comment on this task to choose") + ")")
		}
	} else {
		b.WriteString("\n\n(" + tr("Reply with a comment on this task to continue") + ")")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 先刷出本轮已缓存的步骤（若仍有效）。
	if ae := g.lookupActiveTaskExec(execID); ae != nil {
		g.flushActiveTaskSteps(ctx, tc, ae, false)
	}

	cid, cerr := tc.CreateTaskComment(ctx, bot.Profile, taskGUID, b.String(), wctx)
	if cerr != nil {
		log.Printf("lark task agent %s write question comment for %s: %v", bot.Name, taskGUID, cerr)
	}

	// 即使问题评论写入失败，受控模式仍必须报 BLOCKED，避免飞书端误以为仍在运行。
	var stateErr error
	if isControlled {
		if !run.StartAccepted {
			_ = tc.ReportTaskCommandResult(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskCommandActionStart, TaskCommandResultAccepted, "")
		}
		stateErr = tc.ReportTaskExecutionState(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskExecStateBlocked, "")
		if stateErr != nil {
			log.Printf("lark task agent %s report BLOCKED for %s: %v", bot.Name, taskGUID, stateErr)
		}
	} else {
		g.patchLegacyTaskStatusBestEffort(ctx, tc, bot.Profile, taskGUID, TaskAgentStatusWaitingHuman, tr("Waiting for confirmation"))
	}

	unlock = g.lockTaskGUID(bot.ID, taskGUID)
	cur, curOK := g.loadCurrentTaskRun(bot.ID, taskGUID)
	if curOK && (cur.Generation != gen || cur.StopRequested || cur.State == store.LarkTaskRunClosed) {
		unlock()
		return
	}
	if !curOK {
		cur = run
	}
	cur.State = store.LarkTaskRunWaitingHuman
	cur.PendingQuestionID = questionID
	cur.PendingQuestionText = truncateTaskUTF8(strings.TrimSpace(question), 500, 1500)
	if isControlled && stateErr == nil {
		cur.StartAccepted = true
		cur.ReportedExecState = TaskExecStateName(TaskExecStateBlocked)
	}
	if cid != "" {
		cur.QuestionCommentID = cid
		cur.OwnCommentIDs = appendUniqueString(cur.OwnCommentIDs, cid)
		if cur.QuestionComments == nil {
			cur.QuestionComments = map[string]string{}
		}
		cur.QuestionComments[questionID] = cid
	}
	if cerr != nil {
		cur.LastWriteError = sanitizeTaskErrorForUI(cerr)
		g.setTaskWriteError(bot.ID, cur.LastWriteError)
	} else if stateErr != nil {
		cur.LastWriteError = sanitizeTaskErrorForUI(stateErr)
		g.setTaskWriteError(bot.ID, cur.LastWriteError)
	}
	_ = g.saveTaskRun(cur)
	unlock()
}

func (g *Gateway) onTaskQuestionAnswered(questionID string) bool {
	ts, ok := g.taskRunStore()
	if !ok {
		return false
	}
	snap, ok := g.host.QuestionSnapshot(questionID)
	if !ok || snap.Discussion == "" {
		return false
	}
	// 先查讨论归属以定位 (botID, taskGUID)，但真正读写 run 必须进任务锁后重新加载，防止旧快照覆写新轮！
	peek, err := ts.GetTaskRunByDiscussion(snap.Discussion)
	if err != nil {
		return false
	}
	bot, ok := g.botByID(peek.BotID)
	if !ok || !bot.Enabled || !bot.TaskAgentEnabled() {
		return true
	}

	unlock := g.lockTaskGUID(bot.ID, peek.TaskGUID)
	run, ok := g.loadCurrentTaskRun(bot.ID, peek.TaskGUID)
	if !ok || run.PendingQuestionID != questionID {
		unlock()
		return true
	}
	if run.CurrentExecID != "" && snap.Execution != "" && run.CurrentExecID != snap.Execution {
		unlock()
		return true
	}
	if run.StopRequested || isTerminalTaskRunState(run.State) {
		unlock()
		return true
	}
	// 核查该 X 是否仍有其他挂起问题，仅在不再 waiting 时切回 RUNNING。
	if execSnap, exists, serr := g.snapshotTaskExec(run.CurrentExecID); serr == nil && exists && execSnap.State == store.ExecWaiting {
		unlock()
		return true
	}
	run.PendingQuestionID = ""
	run.PauseSeq++
	run.State = store.LarkTaskRunRunning
	run.ReportedExecState = ""
	_ = g.saveTaskRunCAS(run, run.Generation)
	isControlled := run.ExecutionID != ""
	unlock()

	if tc, ok := g.taskClient(); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if isControlled {
			g.reportControlledRunningAfterResume(ctx, tc, bot, run)
		} else {
			g.patchLegacyTaskStatusBestEffort(ctx, tc, bot.Profile, run.TaskGUID, TaskAgentStatusInProgress, tr("In progress"))
		}
		cancel()
	}
	return true
}

func (g *Gateway) onTaskExecFinished(discKey, execID, outcome, body string, binding store.LarkBinding, bot BotConfig) {
	tc, ok := g.taskClient()
	if !ok {
		return
	}
	taskGUID, ok := ParseTaskChatID(binding.ChatID)
	if !ok {
		return
	}

	// 持锁校验代际、归属、停止态与已确认终态，防止旧执行迟到回调在持锁前就写飞书。
	unlock := g.lockTaskGUID(bot.ID, taskGUID)
	run, hasRun := g.loadCurrentTaskRun(bot.ID, taskGUID)
	if !hasRun {
		// 仅传统测试/无预建 run 时兜底初始化；若无 exec 归属则不伪造受控执行。
		run = store.LarkTaskRun{
			BotID:         bot.ID,
			TaskGUID:      taskGUID,
			DiscussionKey: discKey,
			Trust:         trustString(binding.IsOwner),
			State:         store.LarkTaskRunRunning,
			CurrentExecID: execID,
			Generation:    1,
		}
	} else {
		if run.State == store.LarkTaskRunClosed {
			unlock()
			g.invalidateActiveTaskExec(execID)
			return
		}
		if run.CurrentExecID != "" && execID != "" && run.CurrentExecID != execID {
			unlock()
			g.invalidateActiveTaskExec(execID)
			return
		}
		if run.ResultApplied && run.CurrentExecID == execID && (run.ExecutionID == "" || run.ConfirmedTerminalState != "") {
			unlock()
			g.invalidateActiveTaskExec(execID)
			return
		}
	}
	gen := run.Generation
	isControlled := run.ExecutionID != ""
	stopRequested := run.StopRequested
	unlock()

	// 先处理 STOP：受控模式下若已请求停止，丢弃缓冲步骤，只确保上报 STOPPED，绝不覆写成 FAILED。
	if stopRequested {
		g.invalidateActiveTaskExec(execID)
		if isControlled && run.ConfirmedTerminalState == "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			g.finalizeControlledStop(ctx, tc, bot, run)
			cancel()
		}
		return
	}

	// 普通终态：刷出本轮剩余执行步骤并移除进度跟踪。
	isExternalExec := false
	if ae := g.removeActiveTaskExec(execID); ae != nil {
		isExternalExec = ae.isExternal
		if !ae.superseded && ae.generation == gen {
			fctx, fcancel := context.WithTimeout(context.Background(), 10*time.Second)
			g.flushActiveTaskSteps(fctx, tc, ae, true)
			fcancel()
		}
	}
	snap, snapExists, _ := g.snapshotTaskExec(execID)
	if !isExternalExec && snapExists && snap.IsExternal {
		isExternalExec = true
	}

	// 优先读取原生执行同事务落盘的结构化原始回复，防止重启对账丢失 posse-task 尾块。
	effectiveBody := body
	if cs, ok := g.taskControlledStore(); ok && execID != "" {
		if savedRes, rerr := cs.GetTaskExecResult(execID); rerr == nil && strings.TrimSpace(savedRes.RawBody) != "" {
			if strings.TrimSpace(effectiveBody) == "" || effectiveBody == savedRes.CleanBody {
				effectiveBody = savedRes.RawBody
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 再次在锁下加载最新 run（防止刷步骤期间被新 START 或 STOP 抢占）。
	unlock = g.lockTaskGUID(bot.ID, taskGUID)
	if cur, ok := g.loadCurrentTaskRun(bot.ID, taskGUID); ok {
		if cur.Generation != gen || (cur.CurrentExecID != "" && execID != "" && cur.CurrentExecID != execID) || cur.State == store.LarkTaskRunClosed {
			unlock()
			return
		}
		if cur.StopRequested {
			unlock()
			if cur.ExecutionID != "" && cur.ConfirmedTerminalState == "" {
				g.finalizeControlledStop(ctx, tc, bot, cur)
			}
			return
		}
		run = cur
	}
	wctx := writeCtxForRun(run)
	unlock()

	cleanBody, spec, hasSpec := ParseTaskResultSpec(effectiveBody)

	// 1. need_help 终态暂停
	if outcome == "done" && hasSpec && spec.Status == "need_help" {
		qText := redactTaskSensitiveText(firstNonEmpty(spec.Question, cleanBody, tr("Additional input is required before continuing.")))
		qKey := outputIdemKey(execID, "need_help", qText)
		var commentErr, stateErr error
		if !slices.Contains(run.AppliedOutputKeys, qKey) {
			cid, err := g.writeTaskCommentOrFallback(ctx, tc, bot.Profile, taskGUID, qText, "question", wctx, execID, &run)
			if err != nil {
				commentErr = err
				log.Printf("lark task agent %s write need_help comment %s: %v", bot.Name, taskGUID, err)
			} else {
				if cid != "" {
					run.QuestionCommentID = cid
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, qKey)
			}
		}
		if isControlled {
			if !run.StartAccepted {
				if err := tc.ReportTaskCommandResult(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskCommandActionStart, TaskCommandResultAccepted, ""); err == nil {
					run.StartAccepted = true
				}
			}
			stateErr = tc.ReportTaskExecutionState(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskExecStateBlocked, "")
			if stateErr != nil {
				log.Printf("lark task agent %s report BLOCKED (need_help) %s: %v", bot.Name, taskGUID, stateErr)
			} else {
				run.ReportedExecState = TaskExecStateName(TaskExecStateBlocked)
			}
		} else {
			if err := tc.PatchTaskAgentStatus(ctx, bot.Profile, taskGUID, TaskAgentStatusWaitingHuman, tr("Waiting for confirmation"), TaskWriteContext{}); err != nil {
				stateErr = err
				log.Printf("lark task agent patch status=3 task=%s: %v", taskGUID, err)
			}
		}

		unlock = g.lockTaskGUID(bot.ID, taskGUID)
		if cur, ok := g.loadCurrentTaskRun(bot.ID, taskGUID); ok {
			if cur.Generation != gen || cur.State == store.LarkTaskRunClosed {
				unlock()
				return
			}
			if cur.StopRequested {
				// 写评论或报 BLOCKED 期间收到了 STOP，直接收敛为 STOPPED。
				unlock()
				if cur.ExecutionID != "" && cur.ConfirmedTerminalState == "" {
					g.finalizeControlledStop(ctx, tc, bot, cur)
				}
				return
			}
		}
		run.State = store.LarkTaskRunWaitingHuman
		run.TurnFinished = true
		run.PendingQuestionID = ""
		run.PendingQuestionText = truncateTaskUTF8(qText, 500, 1500)
		// need_help 写完且状态已报则标记本轮结果已落盘；若写失败留待恢复补报。
		if commentErr == nil && stateErr == nil {
			run.ResultApplied = true
			run.LastWriteError = ""
			run.WriteRetryCount = 0
			run.NextRetryAt = time.Time{}
			g.setTaskWriteError(bot.ID, "")
		} else {
			run.ResultApplied = false
			werr := firstNonNilErr(stateErr, commentErr)
			run.LastWriteError = sanitizeTaskErrorForUI(werr)
			run.WriteRetryCount++
			run.NextRetryAt = g.nextTaskRetryAt(run.WriteRetryCount)
			g.setTaskWriteError(bot.ID, run.LastWriteError)
		}
		_ = g.saveTaskRun(run)
		unlock()
		return
	}

	// 2. 取消/停止终态（非飞书 STOP 触发的本地停止）
	if isControlled && (outcome == store.ExecCancelled || outcome == store.ExecStopped) {
		stateErr := tc.ReportTaskExecutionState(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskExecStateStopped, "")
		unlock = g.lockTaskGUID(bot.ID, taskGUID)
		if cur, ok := g.loadCurrentTaskRun(bot.ID, taskGUID); ok && cur.Generation != gen {
			unlock()
			return
		}
		run.State = store.LarkTaskRunStopped
		run.TurnFinished = true
		run.DecidedTerminalState = TaskExecStateName(TaskExecStateStopped)
		if stateErr == nil {
			run.ReportedExecState = TaskExecStateName(TaskExecStateStopped)
			run.ConfirmedTerminalState = TaskExecStateName(TaskExecStateStopped)
			run.ResultApplied = true
			run.LastWriteError = ""
			g.setTaskWriteError(bot.ID, "")
		} else {
			run.ResultApplied = false
			run.LastWriteError = sanitizeTaskErrorForUI(stateErr)
			run.WriteRetryCount++
			run.NextRetryAt = g.nextTaskRetryAt(run.WriteRetryCount)
			g.setTaskWriteError(bot.ID, run.LastWriteError)
		}
		_ = g.saveTaskRun(run)
		unlock()
		return
	}

	// 3. 成功或失败终态（一旦已锁定 FAILED，绝不翻盘改报 COMPLETED）。
	isSuccess := outcome == "done" && (!hasSpec || spec.Status != "failed")
	if run.DecidedTerminalState == TaskExecStateName(TaskExecStateFailed) {
		isSuccess = false
	}

	var writeErr error
	var failReason string
	if isSuccess {
		// 3.1 链接交付（text_deliveries）
		if len(spec.Links) > 0 {
			urls := make([]string, 0, len(spec.Links))
			for _, l := range spec.Links {
				urls = append(urls, l.URL)
			}
			lKey := outputIdemKey(execID, "links", strings.Join(urls, ","))
			if !slices.Contains(run.AppliedOutputKeys, lKey) {
				if err := tc.AppendTaskTextDeliveries(ctx, bot.Profile, taskGUID, urls, wctx); err != nil {
					log.Printf("lark task agent %s append text_deliveries %s: %v", bot.Name, taskGUID, err)
					if writeErr == nil {
						writeErr = err
					}
				} else {
					run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, lKey)
				}
			}
		}

		// 3.2 工作区文件交付：四重 owner 校验 + 句柄复制到私有临时目录防 TOCTOU。
		hasOwnerEvidence := !snapExists || snap.Trust == "" || snap.Trust == store.TrustOwner
		allowFileDelivery := run.Trust == store.TrustOwner && binding.IsOwner && !isExternalExec && hasOwnerEvidence && bot.TaskAgent != nil && bot.TaskAgent.AllowFileDelivery
		if allowFileDelivery && len(spec.Files) > 0 {
			roots := g.allowedTaskDeliveryRoots(discKey, binding.WorkspaceID)
			for idx, rawPath := range spec.Files {
				fKey := outputIdemKey(execID, fmt.Sprintf("file:%d", idx), rawPath)
				if slices.Contains(run.AppliedOutputKeys, fKey) {
					continue
				}
				stagedPath, cleanup, serr := StageTaskDeliveryFile(rawPath, roots)
				if serr != nil {
					log.Printf("lark task agent %s rejected file delivery %q: %v", bot.Name, rawPath, serr)
					continue
				}
				uerr := tc.UploadTaskDelivery(ctx, bot.Profile, taskGUID, stagedPath, wctx)
				cleanup()
				if uerr != nil {
					log.Printf("lark task agent %s upload file delivery %q: %v", bot.Name, rawPath, uerr)
					if writeErr == nil {
						writeErr = uerr
					}
					continue
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, fKey)
			}
		}

		// 3.3 结果正文写入评论（超长自动拆为 .md 附件上传 + 通知评论两步幂等动作）
		replyText := strings.TrimSpace(cleanBody)
		if replyText == "" {
			replyText = tr("Task completed.")
		}
		replyText = redactTaskSensitiveText(replyText)
		cKey := outputIdemKey(execID, "reply", replyText)
		if !slices.Contains(run.AppliedOutputKeys, cKey) {
			cid, err := g.writeTaskCommentOrFallback(ctx, tc, bot.Profile, taskGUID, replyText, "result", wctx, execID, &run)
			if err != nil {
				log.Printf("lark task agent %s write result comment %s: %v", bot.Name, taskGUID, err)
				run.LastError = sanitizeTaskErrorForUI(err)
				if writeErr == nil {
					writeErr = err
				}
			} else {
				if cid != "" {
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, cKey)
			}
		}
		run.State = store.LarkTaskRunDone
		run.DecidedTerminalState = TaskExecStateName(TaskExecStateCompleted)
	} else {
		reason := strings.TrimSpace(cleanBody)
		if reason == "" {
			reason = outcome
		}
		failReason = truncateTaskUTF8(redactTaskSensitiveText(reason), 400, 1200)
		errComment := fmt.Sprintf("%s (%s): %s", tr("Task execution did not complete"), outcome, failReason)
		fKey := outputIdemKey(execID, "failure", errComment)
		if !slices.Contains(run.AppliedOutputKeys, fKey) {
			if cid, err := tc.CreateTaskComment(ctx, bot.Profile, taskGUID, errComment, wctx); err != nil {
				log.Printf("lark task agent %s write failure comment %s: %v", bot.Name, taskGUID, err)
			} else {
				if cid != "" {
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, fKey)
			}
		}
		run.State = store.LarkTaskRunFailed
		run.LastError = failReason
		run.DecidedTerminalState = TaskExecStateName(TaskExecStateFailed)
	}

	// 4. 终态状态回写：受控模式走 ReportTaskExecutionState，传统模式走 PatchTaskAgentStatus(4)。
	var statusErr error
	settledUnretryableFail := false
	if isControlled {
		if !run.StartAccepted {
			if err := tc.ReportTaskCommandResult(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskCommandActionStart, TaskCommandResultAccepted, ""); err == nil {
				run.StartAccepted = true
			}
		}
		if writeErr != nil && isSuccess {
			// 核心结果写入失败：若是业务参数/权限等不可重试错误，锁定 FAILED 并汇报，汇报成功后收敛为终态避免死循环。
			if !isRetryableTaskCLIError(writeErr) && run.WriteRetryCount >= 1 {
				failReason = sanitizeTaskFeedbackReason(writeErr.Error())
				run.State = store.LarkTaskRunFailed
				run.LastError = failReason
				run.DecidedTerminalState = TaskExecStateName(TaskExecStateFailed)
				statusErr = tc.ReportTaskExecutionState(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskExecStateFailed, failReason)
				settledUnretryableFail = true
			} else {
				statusErr = writeErr
			}
		} else if isSuccess {
			statusErr = tc.ReportTaskExecutionState(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskExecStateCompleted, "")
		} else {
			statusErr = tc.ReportTaskExecutionState(ctx, bot.Profile, taskGUID, run.ExecutionID, TaskExecStateFailed, sanitizeTaskFeedbackReason(failReason))
		}
		if statusErr != nil {
			log.Printf("lark task agent %s report terminal state %s task=%s exec=%s: %v",
				bot.Name, run.DecidedTerminalState, taskGUID, run.ExecutionID, statusErr)
		}
	} else {
		if writeErr != nil && isSuccess && !isRetryableTaskCLIError(writeErr) && run.WriteRetryCount >= 1 {
			failReason = sanitizeTaskFeedbackReason(writeErr.Error())
			run.State = store.LarkTaskRunFailed
			run.LastError = failReason
			settledUnretryableFail = true
		}
		if err := tc.PatchTaskAgentStatus(ctx, bot.Profile, taskGUID, TaskAgentStatusCompleted, tr("Completed"), TaskWriteContext{}); err != nil {
			statusErr = err
			log.Printf("lark task agent patch status=4 task=%s: %v", taskGUID, err)
		}
	}

	unlock = g.lockTaskGUID(bot.ID, taskGUID)
	if cur, ok := g.loadCurrentTaskRun(bot.ID, taskGUID); ok {
		if cur.Generation != gen || cur.State == store.LarkTaskRunClosed {
			unlock()
			return
		}
		if cur.StopRequested && cur.ConfirmedTerminalState == "" {
			unlock()
			if cur.ExecutionID != "" {
				g.finalizeControlledStop(ctx, tc, bot, cur)
			}
			return
		}
	}
	run.PendingQuestionID = ""
	run.TurnFinished = true

	// 杜绝假完成：仅当终态回写与核心正文均成功，或不可重试写错误已成功回报 FAILED 终态时，才标记 ResultApplied=true。
	finalErr := firstNonNilErr(statusErr, writeErr)
	if settledUnretryableFail {
		finalErr = statusErr
	}
	if finalErr == nil {
		run.ResultApplied = true
		if isControlled {
			run.ReportedExecState = run.DecidedTerminalState
			run.ConfirmedTerminalState = run.DecidedTerminalState
			_ = g.saveTaskCommand(store.LarkTaskCommand{
				BotID:            bot.ID,
				TaskGUID:         taskGUID,
				ExecutionID:      run.ExecutionID,
				StartDecision:    "accepted",
				StartReported:    true,
				TerminalState:    run.ConfirmedTerminalState,
				TerminalReason:   sanitizeTaskFeedbackReason(failReason),
				TerminalReported: true,
			})
		}
		run.LastWriteError = ""
		run.WriteRetryCount = 0
		run.NextRetryAt = time.Time{}
		g.setTaskWriteError(bot.ID, "")
	} else {
		run.ResultApplied = false
		run.LastWriteError = sanitizeTaskErrorForUI(finalErr)
		run.WriteRetryCount++
		run.NextRetryAt = g.nextTaskRetryAt(run.WriteRetryCount)
		g.setTaskWriteError(bot.ID, run.LastWriteError)
	}
	_ = g.saveTaskRun(run)
	unlock()
}

func (g *Gateway) tickTaskProgress(ctx context.Context) {
	tc, ok := g.taskClient()
	if !ok {
		return
	}
	g.mu.Lock()
	items := make([]*activeTaskExec, 0, len(g.activeTaskExecs))
	for _, ae := range g.activeTaskExecs {
		items = append(items, ae)
	}
	shouldPeriodicReconcile := g.lastTaskReconcileAt.IsZero() || g.now().Sub(g.lastTaskReconcileAt) >= taskReconcileInterval
	if shouldPeriodicReconcile {
		g.lastTaskReconcileAt = g.now()
	}
	g.mu.Unlock()

	now := g.now()
	for _, ae := range items {
		snap, exists, serr := g.snapshotTaskExec(ae.execID)
		if serr != nil || !exists {
			continue
		}
		if !isActiveExecState(snap.State) {
			g.removeActiveTaskExec(ae.execID)
			// 即使关闭了 syncSteps，若本地已进入终态但异步回调丢失，也可触发补偿对账。
			if !isActiveOrQueuedExecState(snap.State) {
				if bot, ok := g.botByID(ae.botID); ok && bot.Enabled && bot.TaskAgentEnabled() {
					go g.reconcileSingleTaskRun(ctx, bot, ae.taskGUID)
				}
			}
			continue
		}
		if !ae.syncSteps {
			continue
		}
		ae.mu.Lock()
		if ae.closed || ae.superseded {
			ae.mu.Unlock()
			continue
		}
		var stepText string
		if snap.PendingApproval && ae.lastPhase != "waiting_permission" {
			ae.lastPhase = "waiting_permission"
			stepText = tr("Waiting for permission approval")
		} else if snap.Phase != "" && snap.Phase != ae.lastPhase {
			ae.lastPhase = snap.Phase
			stepText = taskPhaseLabel(snap.Phase)
		} else if !ae.isExternal && snap.Tool != "" && (snap.Tool != ae.lastTool || now.Sub(ae.lastToolAt) >= taskToolStepWindow) {
			// 仅上报工具名，绝不上报 ToolInput（防命令行/路径/密钥泄露）
			ae.lastTool = snap.Tool
			ae.lastToolAt = now
			stepText = tr("Running tool: ") + snap.Tool
		}
		stepText = strings.TrimSpace(redactTaskSensitiveText(stepText))
		if stepText != "" && stepText != ae.lastStepText && ae.stepCount+len(ae.pendingSteps) < maxTaskStepsPerRun {
			ae.lastStepText = stepText
			ae.pendingSteps = append(ae.pendingSteps, TaskStep{
				Content:   stepText,
				Timestamp: now.Unix(),
			})
		}
		shouldFlush := len(ae.pendingSteps) >= taskStepFlushBatchSize ||
			(len(ae.pendingSteps) > 0 && now.Sub(ae.lastFlushAt) >= taskStepFlushInterval)
		ae.mu.Unlock()

		if shouldFlush {
			fctx, fcancel := context.WithTimeout(ctx, 10*time.Second)
			g.flushActiveTaskSteps(fctx, tc, ae, false)
			fcancel()
		}
	}

	if shouldPeriodicReconcile {
		go g.reconcileDueTaskRuns(ctx)
	}
}

func (g *Gateway) flushActiveTaskSteps(ctx context.Context, tc TaskClient, ae *activeTaskExec, closing bool) {
	ae.mu.Lock()
	if closing {
		ae.closed = true
	}
	if ae.superseded || len(ae.pendingSteps) == 0 || ae.stepCount >= maxTaskStepsPerRun {
		ae.pendingSteps = nil
		ae.mu.Unlock()
		return
	}
	// 发送前复查代际归属：已被 STOP 或新 START 取代则立即丢弃。
	if cur, ok := g.loadCurrentTaskRun(ae.botID, ae.taskGUID); ok {
		if cur.Generation != ae.generation || cur.StopRequested || cur.State == store.LarkTaskRunClosed {
			ae.superseded = true
			ae.pendingSteps = nil
			ae.mu.Unlock()
			return
		}
	}
	remain := maxTaskStepsPerRun - ae.stepCount
	batch := append([]TaskStep(nil), ae.pendingSteps...)
	if len(batch) > remain {
		batch = batch[:remain]
	}
	ae.pendingSteps = nil
	nextSeq := ae.stepSeq + 1
	ae.lastFlushAt = g.now()
	wctx := TaskWriteContext{}
	if ae.executionID != "" {
		wctx = TaskWriteContext{TaskGUID: ae.taskGUID, ExecutionID: ae.executionID}
	}
	ae.mu.Unlock()

	idem := outputIdemKey(ae.execID, fmt.Sprintf("steps:%d", nextSeq), fmt.Sprintf("%d", len(batch)))
	if err := tc.AppendTaskSteps(ctx, ae.profile, ae.taskGUID, idem, batch, wctx); err != nil {
		log.Printf("lark task agent append steps %s: %v", ae.taskGUID, err)
		return
	}
	ae.mu.Lock()
	ae.stepSeq = nextSeq
	ae.stepCount += len(batch)
	ae.mu.Unlock()
}

// reconcileDueTaskRuns 周期检查到期需要重试回写或对账的飞书任务（不依赖长连接断开重连）。
func (g *Gateway) reconcileDueTaskRuns(ctx context.Context) {
	cfg := g.Config()
	for _, b := range cfg.Bots {
		if ctx.Err() != nil {
			return
		}
		if !b.Enabled || !b.TaskAgentEnabled() {
			continue
		}
		g.reconcileTaskRunsOnReady(ctx, b)
	}
}

func (g *Gateway) reconcileSingleTaskRun(ctx context.Context, bot BotConfig, taskGUID string) {
	run, ok := g.loadCurrentTaskRun(bot.ID, taskGUID)
	if !ok {
		return
	}
	g.reconcileOneTaskRun(ctx, bot, run)
}

// reconcileTaskRunsOnReady 在任务事件长连接就绪、进程重启恢复或周期补偿时，补齐未确认的受控回执、停止或结果回写。
func (g *Gateway) reconcileTaskRunsOnReady(ctx context.Context, bot BotConfig) {
	var runs []store.LarkTaskRun
	var err error
	if cs, ok := g.taskControlledStore(); ok {
		runs, err = cs.ListTaskRunsForReconcile(bot.ID)
	} else if ts, ok := g.taskRunStore(); ok {
		runs, err = ts.ListTaskRunsByStates(bot.ID, store.LarkTaskRunReceived, store.LarkTaskRunRunning, store.LarkTaskRunWaitingHuman)
	}
	if err != nil || len(runs) == 0 {
		return
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		g.reconcileOneTaskRun(ctx, bot, run)
	}
}

func (g *Gateway) reconcileOneTaskRun(ctx context.Context, bot BotConfig, run store.LarkTaskRun) {
	tc, ok := g.taskClient()
	if !ok {
		return
	}
	// 退避窗口未到或超过重试预算时跳过（防止无休止打接口）。
	if !run.NextRetryAt.IsZero() && g.now().Before(run.NextRetryAt) {
		return
	}
	if run.WriteRetryCount >= maxTaskWriteRetries {
		return
	}
	if run.State == store.LarkTaskRunClosed {
		return
	}

	// 1. 停止未确认终态：补停并补报 STOPPED。
	if run.StopRequested && run.ExecutionID != "" && run.ConfirmedTerminalState == "" {
		if run.CurrentExecID != "" && !run.TurnFinished {
			if snap, exists, serr := g.snapshotTaskExec(run.CurrentExecID); serr == nil && exists && isActiveOrQueuedExecState(snap.State) {
				_, _ = g.stopTaskExec(run.CurrentExecID, "reconcile pending stop")
			}
		}
		g.finalizeControlledStop(ctx, tc, bot, run)
		return
	}

	if run.ResultApplied && (run.ExecutionID == "" || run.ConfirmedTerminalState != "") {
		return
	}
	if run.CurrentExecID == "" {
		return
	}

	// 2. 受控 START 尚未确认 ACCEPTED 时先补报。
	if run.ExecutionID != "" && !run.StartAccepted && (run.State == store.LarkTaskRunReceived || run.State == store.LarkTaskRunRunning) {
		g.reportControlledStartProgress(ctx, tc, bot, run)
	}

	// 3. 三态检查本地执行快照：存储出错绝不误判为中断，挂起等待下次对账。
	snap, exists, serr := g.snapshotTaskExec(run.CurrentExecID)
	if serr != nil {
		log.Printf("lark task agent reconcile snapshot %s err: %v", run.CurrentExecID, serr)
		return
	}
	if exists && isActiveOrQueuedExecState(snap.State) {
		if g.lookupActiveTaskExec(run.CurrentExecID) == nil {
			g.registerActiveTaskExec(bot, run, run.CurrentExecID, run.Trust != store.TrustOwner)
		}
		return
	}

	binding, berr := g.host.ActiveBinding(bot.ID, TaskChatID(run.TaskGUID))
	if berr != nil {
		binding = store.LarkBinding{
			BotID:         bot.ID,
			ChatID:        TaskChatID(run.TaskGUID),
			ChatType:      "task",
			DiscussionKey: run.DiscussionKey,
			IsOwner:       run.Trust == store.TrustOwner,
		}
	}
	if !exists {
		g.onTaskExecFinished(run.DiscussionKey, run.CurrentExecID, store.ExecFailed, tr("Daemon restarted; previous task execution was interrupted."), binding, bot)
		return
	}

	// 优先从本机私有结果表恢复完整原始回复（含 posse-task 尾块），否则回退 ExecutionReply。
	reply := ""
	hasReply := false
	if cs, ok := g.taskControlledStore(); ok {
		if savedRes, rerr := cs.GetTaskExecResult(run.CurrentExecID); rerr == nil && strings.TrimSpace(savedRes.RawBody) != "" {
			reply = savedRes.RawBody
			hasReply = true
		}
	}
	if !hasReply {
		if r, rok := g.host.ExecutionReply(run.CurrentExecID); rok {
			reply = r
			hasReply = true
		}
	}
	if !hasReply && snap.State == store.ExecDone {
		// 找不到可信结果时禁止合成“成功”，记录告警等待人工检查。
		log.Printf("lark task agent reconcile task=%s exec=%s done without reply; refusing to synthesize success", run.TaskGUID, run.CurrentExecID)
		g.recordTaskWriteFailure(bot.ID, run.TaskGUID, run.Generation, errors.New("execution finished without persisted reply"))
		return
	}
	g.onTaskExecFinished(run.DiscussionKey, run.CurrentExecID, snap.State, reply, binding, bot)
}

func (g *Gateway) registerActiveTaskExec(bot BotConfig, run store.LarkTaskRun, execID string, isExternal bool) {
	if execID == "" {
		return
	}
	syncSteps := bot.TaskAgent == nil || bot.TaskAgent.EffectiveSyncSteps()
	g.mu.Lock()
	if g.activeTaskExecs == nil {
		g.activeTaskExecs = map[string]*activeTaskExec{}
	}
	if cur, exists := g.activeTaskExecs[execID]; exists && cur.generation == run.Generation && !cur.superseded {
		g.mu.Unlock()
		return
	}
	g.activeTaskExecs[execID] = &activeTaskExec{
		botID:       bot.ID,
		profile:     bot.Profile,
		taskGUID:    run.TaskGUID,
		discKey:     run.DiscussionKey,
		execID:      execID,
		executionID: run.ExecutionID,
		generation:  run.Generation,
		isExternal:  isExternal,
		syncSteps:   syncSteps,
		lastFlushAt: g.now(),
		stepSeq:     run.StepSeq,
		stepCount:   run.StepCount,
	}
	g.mu.Unlock()
}

func (g *Gateway) lookupActiveTaskExec(execID string) *activeTaskExec {
	if execID == "" {
		return nil
	}
	g.mu.Lock()
	ae := g.activeTaskExecs[execID]
	g.mu.Unlock()
	return ae
}

func (g *Gateway) removeActiveTaskExec(execID string) *activeTaskExec {
	if execID == "" {
		return nil
	}
	g.mu.Lock()
	ae := g.activeTaskExecs[execID]
	delete(g.activeTaskExecs, execID)
	g.mu.Unlock()
	return ae
}

func (g *Gateway) invalidateActiveTaskExec(execID string) {
	if ae := g.removeActiveTaskExec(execID); ae != nil {
		ae.mu.Lock()
		ae.superseded = true
		ae.closed = true
		ae.pendingSteps = nil
		ae.mu.Unlock()
	}
}

func (g *Gateway) writeTaskCommentOrFallback(ctx context.Context, tc TaskClient, profile, taskGUID, content, label string, wctx TaskWriteContext, execID string, run *store.LarkTaskRun) (string, error) {
	if !ExceedsTaskCommentLimit(content) {
		return tc.CreateTaskComment(ctx, profile, taskGUID, content, wctx)
	}
	// 超长正文拆成「上传 .md 附件」与「发通知评论」两步幂等动作，避免通知失败重试时重复上传附件。
	mdUploadKey := outputIdemKey(execID, "oversized_md:"+label, content)
	name := fmt.Sprintf("posse-%s-%s.md", label, outputIdemKey(execID, label, "filename"))
	uploaded := run != nil && slices.Contains(run.AppliedOutputKeys, mdUploadKey)
	if !uploaded {
		tmpDir, err := os.MkdirTemp("", "posse-task-delivery-*")
		if err == nil {
			mdPath := filepath.Join(tmpDir, name)
			if werr := os.WriteFile(mdPath, []byte(content), 0o600); werr == nil {
				if uerr := tc.UploadTaskDelivery(ctx, profile, taskGUID, mdPath, wctx); uerr == nil {
					uploaded = true
					if run != nil {
						run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, mdUploadKey)
					}
				}
			}
			_ = os.RemoveAll(tmpDir)
		}
	}
	if uploaded {
		notice := fmt.Sprintf("%s (%s)", tr("Reply exceeded the Feishu comment limit and was uploaded as a Markdown deliverable"), name)
		return tc.CreateTaskComment(ctx, profile, taskGUID, notice, wctx)
	}
	truncated := truncateTaskUTF8(content, MaxTaskCommentRunes-60, MaxTaskCommentBytes-180) + "\n\n(" + tr("truncated") + ")"
	return tc.CreateTaskComment(ctx, profile, taskGUID, truncated, wctx)
}

func (g *Gateway) downloadTaskAttachments(ctx context.Context, tc TaskClient, profile string, atts []TaskAttachment) ([]string, []string, func()) {
	noop := func() {}
	if len(atts) == 0 {
		return nil, nil, noop
	}
	tmpDir, err := os.MkdirTemp("", "posse-task-att-*")
	if err != nil {
		return nil, []string{"failed to prepare attachment temp directory"}, noop
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	var paths, notes []string
	var totalBytes int64
	attempts := 0
	for _, att := range atts {
		if ctx.Err() != nil {
			break
		}
		if attempts >= MaxTaskAttachmentCount {
			notes = append(notes, fmt.Sprintf("attachment count exceeded limit (%d); remaining attachments skipped", MaxTaskAttachmentCount))
			break
		}
		attempts++
		if att.Size > 0 && totalBytes+att.Size > MaxTaskTotalAttachBytes {
			notes = append(notes, fmt.Sprintf("attachment %s skipped: total size exceeded 200MB limit", firstNonEmpty(att.Name, shortTaskGUID(att.GUID))))
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		p, derr := tc.DownloadTaskAttachment(dctx, profile, att, tmpDir)
		cancel()
		if derr != nil {
			notes = append(notes, fmt.Sprintf("attachment %s could not be downloaded", firstNonEmpty(att.Name, shortTaskGUID(att.GUID))))
			continue
		}
		if st, serr := os.Stat(p); serr == nil {
			if totalBytes+st.Size() > MaxTaskTotalAttachBytes {
				_ = os.Remove(p)
				notes = append(notes, fmt.Sprintf("attachment %s skipped: actual total size exceeded 200MB limit", firstNonEmpty(att.Name, shortTaskGUID(att.GUID))))
				continue
			}
			totalBytes += st.Size()
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		cleanup()
		return nil, notes, noop
	}
	return paths, notes, cleanup
}

func (g *Gateway) enqueueTaskExecution(binding store.LarkBinding, clientID, body, metaHeader string, attachments []string, isOwner bool, callerOpenID, callerAppID, senderName string) (string, error) {
	if ch, ok := g.taskControlHost(); ok {
		return ch.EnqueueTaskOnce(binding, clientID, body, metaHeader, attachments, isOwner, callerOpenID, callerAppID, senderName)
	}
	ids, err := g.postTaskMessageToHost(binding, body, metaHeader, attachments, isOwner, callerOpenID, senderName)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

func (g *Gateway) stopTaskExec(execID, reason string) (store.TaskStopResult, error) {
	if ch, ok := g.taskControlHost(); ok {
		return ch.StopTaskExecIfCurrent(execID, reason)
	}
	if err := g.host.StopExecution(execID); err != nil {
		return store.TaskStopResult{}, err
	}
	return store.TaskStopResult{Outcome: store.TaskStopStoppedActive}, nil
}

func (g *Gateway) snapshotTaskExec(execID string) (ExecSnap, bool, error) {
	if ch, ok := g.taskControlHost(); ok {
		return ch.ExecutionSnapshotDetailed(execID)
	}
	snap, ok := g.host.ExecutionSnapshot(execID)
	return snap, ok, nil
}

func (g *Gateway) postTaskMessageToHost(binding store.LarkBinding, body, metaHeader string, attachments []string, isOwner bool, callerOpenID, senderName string) ([]string, error) {
	if cp, ok := g.host.(callerAwarePoster); ok {
		return cp.PostFromLarkCaller(binding, body, metaHeader, attachments, nil, isOwner, callerOpenID, "", senderName)
	}
	return g.host.PostFromLark(binding, body, metaHeader, attachments, isOwner)
}

func (g *Gateway) checkTaskExternalQuota(bot BotConfig, callerOpenID string) error {
	checker, ok := g.host.(externalQuotaChecker)
	if !ok {
		return nil
	}
	maxConc := defaultTaskMaxConc
	rateLimit := defaultTaskRatePerHour
	if bot.TaskAgent != nil {
		if bot.TaskAgent.MaxConcurrent > 0 {
			maxConc = bot.TaskAgent.MaxConcurrent
		}
		if bot.TaskAgent.RateLimitPerHour > 0 {
			rateLimit = bot.TaskAgent.RateLimitPerHour
		}
	}
	return checker.CheckAndRecordExternalQuota(bot.ID, callerOpenID, maxConc, rateLimit)
}

func (g *Gateway) allowedTaskDeliveryRoots(discKey, workspaceID string) []string {
	if provider, ok := g.host.(taskAllowedRootsProvider); ok {
		return provider.TaskDeliveryAllowedRoots(discKey, workspaceID)
	}
	for _, w := range g.host.Workspaces() {
		if w.ID == workspaceID && w.Path != "" {
			return []string{w.Path}
		}
	}
	return nil
}

func (g *Gateway) commentTaskDeniedOnce(ctx context.Context, tc TaskClient, bot BotConfig, taskGUID, userID string, wctx TaskWriteContext) {
	key := "task_deny:" + taskGUID + ":" + strings.TrimSpace(userID)
	if fresh, err := g.host.MarkEvent(bot.ID, key); err == nil && !fresh {
		return
	}
	cid := g.postTaskNoticeComment(ctx, tc, bot, taskGUID, tr(taskDeniedCommentNotice), wctx)
	if cid != "" {
		if ts, ok := g.taskRunStore(); ok {
			if run, err := ts.GetTaskRun(bot.ID, taskGUID); err == nil {
				run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				_ = ts.SaveTaskRun(run)
			}
		}
	}
}

func (g *Gateway) postTaskNoticeComment(ctx context.Context, tc TaskClient, bot BotConfig, taskGUID, content string, wctx TaskWriteContext) string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cid, err := tc.CreateTaskComment(cctx, bot.Profile, taskGUID, content, wctx)
	if err != nil {
		log.Printf("lark task agent %s comment %s: %v", bot.Name, taskGUID, err)
		return ""
	}
	return cid
}

func (g *Gateway) patchLegacyTaskStatusBestEffort(ctx context.Context, tc TaskClient, profile, taskGUID string, status int, progress string) {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := tc.PatchTaskAgentStatus(pctx, profile, taskGUID, status, progress, TaskWriteContext{}); err != nil {
		log.Printf("lark task agent patch status=%d task=%s: %v", status, taskGUID, err)
	}
}

func (g *Gateway) loadCurrentTaskRun(botID, taskGUID string) (store.LarkTaskRun, bool) {
	if ts, ok := g.taskRunStore(); ok {
		if r, err := ts.GetTaskRun(botID, taskGUID); err == nil {
			return r, true
		}
	}
	return store.LarkTaskRun{}, false
}

func (g *Gateway) saveTaskRun(run store.LarkTaskRun) error {
	if ts, ok := g.taskRunStore(); ok {
		if err := ts.SaveTaskRun(run); err != nil {
			log.Printf("lark task agent save run %s: %v", run.TaskGUID, err)
			return err
		}
	}
	return nil
}

func (g *Gateway) saveTaskRunCAS(run store.LarkTaskRun, expectedGen int64) error {
	if cs, ok := g.taskControlledStore(); ok {
		return cs.SaveTaskRunCAS(run, expectedGen)
	}
	return g.saveTaskRun(run)
}

func (g *Gateway) recordTaskWriteFailure(botID, taskGUID string, expectedGen int64, err error) {
	safeErr := sanitizeTaskErrorForUI(err)
	g.setTaskWriteError(botID, safeErr)
	unlock := g.lockTaskGUID(botID, taskGUID)
	defer unlock()
	cur, ok := g.loadCurrentTaskRun(botID, taskGUID)
	if !ok || (expectedGen > 0 && cur.Generation != expectedGen) {
		return
	}
	cur.LastWriteError = safeErr
	cur.WriteRetryCount++
	cur.NextRetryAt = g.nextTaskRetryAt(cur.WriteRetryCount)
	_ = g.saveTaskRunCAS(cur, cur.Generation)
}

func (g *Gateway) nextTaskRetryAt(retryCount int) time.Time {
	if retryCount <= 1 {
		return g.now().Add(15 * time.Second)
	}
	shift := min(retryCount-1, 5)
	return g.now().Add(time.Duration(15<<shift) * time.Second)
}

func filterTaskPromptComments(comments []TaskComment, ownAppID string, prevOwn map[string]bool, bot BotConfig, ownerOpenID string) ([]TaskComment, bool) {
	out := make([]TaskComment, 0, len(comments))
	hasExternal := false
	ownAppID = strings.TrimSpace(ownAppID)
	for _, c := range comments {
		if prevOwn[c.ID] {
			out = append(out, c)
			continue
		}
		if strings.EqualFold(c.Creator.Type, "app") {
			// 仅信任本应用自身的历史评论，拒绝将其他未知第三方应用评论当作可信上下文。
			if ownAppID == "" || strings.TrimSpace(c.Creator.ID) == ownAppID {
				out = append(out, c)
			}
			continue
		}
		cAllowed, cIsOwner := bot.AllowsTaskUser(c.Creator.ID, ownerOpenID)
		if !cAllowed {
			continue
		}
		if !cIsOwner {
			hasExternal = true
		}
		out = append(out, c)
	}
	return out, hasExternal
}

func isTerminalTaskRunState(state string) bool {
	return state == store.LarkTaskRunDone || state == store.LarkTaskRunFailed || state == store.LarkTaskRunStopped || state == store.LarkTaskRunClosed
}

func isActiveOrQueuedExecState(state string) bool {
	return isActiveExecState(state) || state == store.ExecQueued || state == store.ExecHeld || state == store.ExecBlocked
}

func buildTaskDispatchPrompt(task TaskDetail, subtasks []TaskDetail, comments []TaskComment, attNotes []string, eventKind string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Feishu Task Delegation\n\n- Summary: %s\n- Task GUID: %s\n", strings.TrimSpace(task.Summary), task.GUID)
	if task.TaskID != "" {
		fmt.Fprintf(&b, "- Task ID: %s\n", task.TaskID)
	}
	if task.URL != "" {
		fmt.Fprintf(&b, "- Task URL: %s\n", task.URL)
	}
	if eventKind == "task_reminder_fire" {
		b.WriteString("- Trigger: scheduled reminder fired\n")
	} else if eventKind == "task_agent_start" {
		b.WriteString("- Trigger: controlled start command\n")
	}
	if desc := strings.TrimSpace(task.Description); desc != "" {
		fmt.Fprintf(&b, "\n## Description\n%s\n", desc)
	}
	if task.Origin != nil && len(task.Origin.ReferResources) > 0 {
		var srcLines []string
		for _, r := range task.Origin.ReferResources {
			if r.SourceMessage != nil && strings.TrimSpace(r.SourceMessage.Content) != "" {
				srcLines = append(srcLines, strings.TrimSpace(r.SourceMessage.Content))
			}
		}
		if len(srcLines) > 0 {
			b.WriteString("\n## Source Message Context\n")
			for _, l := range srcLines {
				b.WriteString(l)
				b.WriteByte('\n')
			}
		}
	}
	if len(subtasks) > 0 {
		b.WriteString("\n## Subtasks\n")
		for i, st := range subtasks {
			fmt.Fprintf(&b, "%d. %s (status=%s)\n", i+1, strings.TrimSpace(st.Summary), firstNonEmpty(st.Status, "todo"))
		}
	}
	if len(comments) > 0 {
		b.WriteString("\n## Existing Comments\n")
		for i, c := range comments {
			if strings.TrimSpace(c.Content) == "" {
				continue
			}
			fmt.Fprintf(&b, "%d. [%s] %s\n", i+1, firstNonEmpty(c.Creator.Type, "user"), strings.TrimSpace(c.Content))
		}
	}
	if len(attNotes) > 0 {
		b.WriteString("\n## Attachment Notes\n")
		for _, n := range attNotes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return strings.TrimSpace(b.String())
}

func taskPhaseLabel(phase string) string {
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "queued":
		return tr("Task queued")
	case "starting", "launching":
		return tr("Starting Agent")
	case "running", "thinking", "working":
		return tr("Analyzing and executing")
	case "waiting_permission":
		return tr("Waiting for permission approval")
	default:
		return ""
	}
}

func trustString(isOwner bool) string {
	if isOwner {
		return store.TrustOwner
	}
	return store.TrustExternal
}

func latestCommentID(comments []TaskComment) string {
	if len(comments) == 0 {
		return ""
	}
	cp := append([]TaskComment(nil), comments...)
	sort.SliceStable(cp, func(i, j int) bool {
		return cp[i].CreatedAt < cp[j].CreatedAt
	})
	return cp[len(cp)-1].ID
}

func shortTaskGUID(guid string) string {
	g := strings.TrimSpace(guid)
	if len(g) > 8 {
		return g[:8]
	}
	return g
}

func appendUniqueString(list []string, val string) []string {
	val = strings.TrimSpace(val)
	if val == "" || slices.Contains(list, val) {
		return list
	}
	return append(list, val)
}

func outputIdemKey(execID, kind, content string) string {
	sum := sha1.Sum([]byte(execID + "\x00" + kind + "\x00" + content))
	return hex.EncodeToString(sum[:8])
}

func firstNonNilErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func sanitizeTaskFeedbackReason(raw string) string {
	clean := redactTaskSensitiveText(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
	return truncateTaskUTF8(clean, 240, 720)
}

func sanitizeTaskErrorForUI(err error) string {
	if err == nil {
		return ""
	}
	var envErr *CLIEnvelopeError
	if errors.As(err, &envErr) {
		if envErr.Code != 0 {
			return truncateTaskUTF8(fmt.Sprintf("code %d: %s", envErr.Code, redactTaskSensitiveText(envErr.Message)), 200, 600)
		}
		return truncateTaskUTF8(redactTaskSensitiveText(envErr.Message), 200, 600)
	}
	return sanitizeTaskFeedbackReason(err.Error())
}

func classifyTaskConsumerError(err error) string {
	if err == nil {
		return ""
	}
	var envErr *CLIEnvelopeError
	if errors.As(err, &envErr) {
		if len(envErr.MissingScopes) > 0 || strings.Contains(envErr.Subtype, "scope") || envErr.Subtype == "failed_precondition" {
			return TaskAgentStateScopeMissing
		}
	}
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "missing_scope") || strings.Contains(low, "not subscribed in console") || strings.Contains(low, "scope") {
		return TaskAgentStateScopeMissing
	}
	return TaskAgentStateError
}

var (
	reBearerSecret = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	reKVSecret     = regexp.MustCompile(`(?i)("?(?:app_secret|appSecret|access_token|refresh_token|api_key|apiKey|authorization|password|token|secret)"?\s*[:=]\s*"?)([^",\s}]{6,})`)
)

func redactTaskSensitiveText(s string) string {
	s = reBearerSecret.ReplaceAllString(s, "$1 [REDACTED]")
	s = reKVSecret.ReplaceAllString(s, "$1[REDACTED]")
	return s
}
