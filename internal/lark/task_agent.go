package lark

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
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

// taskAllowedRootsProvider 由 Daemon 实现，返回某讨论/工作区允许上传 task_delivery 文件的根目录列表。
type taskAllowedRootsProvider interface {
	TaskDeliveryAllowedRoots(discKey, workspaceID string) []string
}

type activeTaskExec struct {
	botID        string
	profile      string
	taskGUID     string
	discKey      string
	execID       string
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

func classifyTaskEventTypes(types []string) string {
	hasCreate := false
	hasReminder := false
	hasComment := false
	hasClosed := false
	hasAssign := false
	hasUnknown := false
	for _, t := range types {
		switch strings.TrimSpace(t) {
		case "":
			continue
		case "task_comment_create", "task_comment_reply", "task_comment_update":
			hasComment = true
		case "task_create":
			hasCreate = true
		case "task_reminder_fire":
			hasReminder = true
		case "task_deleted":
			hasClosed = true
		case "task_assignees_update":
			hasAssign = true
		case "task_summary_update", "task_desc_update", "task_followers_update",
			"task_reminders_update", "task_start_due_update", "task_completed_update":
			// 常规编辑/完成字段更新不触发首次接单。
		default:
			hasUnknown = true
		}
	}
	if hasClosed {
		return "task_deleted"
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
	if hasUnknown {
		return "task_status_candidate"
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

func (g *Gateway) handleTaskEventRaw(ctx context.Context, bot BotConfig, raw []byte) {
	ev, ok := ParseTaskEvent(raw)
	if !ok {
		log.Printf("lark task agent %s drop unparsed event: %s", bot.Name, truncateRunes(strings.TrimSpace(string(raw)), 240))
		return
	}
	g.HandleTaskEvent(ctx, bot, ev)
}

// HandleTaskEvent 处理单条 task.task.update_user_access_v2 飞书任务智能体事件。
func (g *Gateway) HandleTaskEvent(ctx context.Context, bot BotConfig, ev TaskEvent) {
	if latest, ok := g.botByID(bot.ID); ok {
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
	if fresh, err := g.host.MarkEvent(bot.ID, "task_evt:"+ev.EventID); err == nil && !fresh {
		return
	}
	kind := classifyTaskEventTypes(ev.EventTypes)
	if kind == "" {
		log.Printf("lark task agent %s ignore event %s task=%s types=%v", bot.Name, ev.EventID, ev.TaskGUID, ev.EventTypes)
		return
	}

	unlock := g.lockTaskGUID(bot.ID, ev.TaskGUID)
	defer unlock()

	if kind == "task_deleted" {
		g.handleTaskDeleted(bot, ev.TaskGUID)
		return
	}
	if kind == "task_comment" {
		g.handleTaskCommentEvent(ctx, tc, bot, ev)
		return
	}
	g.handleTaskCreateOrReminder(ctx, tc, bot, ev, kind)
}

func (g *Gateway) handleTaskDeleted(bot BotConfig, taskGUID string) {
	ts, ok := g.taskRunStore()
	if !ok {
		return
	}
	run, err := ts.GetTaskRun(bot.ID, taskGUID)
	if err != nil {
		return
	}
	run.State = store.LarkTaskRunClosed
	run.PendingQuestionID = ""
	_ = ts.SaveTaskRun(run)
	if run.CurrentExecID != "" {
		g.removeActiveTaskExec(run.CurrentExecID)
	}
}

func (g *Gateway) handleTaskCreateOrReminder(ctx context.Context, tc TaskClient, bot BotConfig, ev TaskEvent, kind string) {
	isUpdateTrigger := kind == "task_assignees_update" || kind == "task_status_candidate"
	// 已有运行记录的任务不再由指派/状态更新事件二次派发，避免重复接单或状态回写回环。
	if isUpdateTrigger {
		if ts, ok := g.taskRunStore(); ok {
			if _, err := ts.GetTaskRun(bot.ID, ev.TaskGUID); err == nil {
				return
			}
		}
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	task, err := tc.GetTask(tctx, bot.Profile, ev.TaskGUID)
	cancel()
	if err != nil {
		log.Printf("lark task agent %s get task %s: %v", bot.Name, ev.TaskGUID, err)
		return
	}
	// 子任务不独立派发；已完成任务不再触发；带提醒/重复规则的新建/指派任务延后到 task_reminder_fire。
	if strings.TrimSpace(task.ParentTaskGUID) != "" || strings.EqualFold(task.Status, "done") {
		return
	}
	if kind != "task_reminder_fire" && (len(task.Reminders) > 0 || strings.TrimSpace(task.RepeatRule) != "") {
		return
	}
	if isUpdateTrigger {
		// 仅当本应用确实是负责人且尚未进入执行/待确认/完成态时才首次接单。
		if !taskHasAppAssignee(task, ev.AppID) {
			log.Printf("lark task agent %s skip %s task=%s types=%v: bot is not assignee", bot.Name, kind, task.GUID, ev.EventTypes)
			return
		}
		if task.AgentTaskStatus >= TaskAgentStatusInProgress {
			return
		}
		if kind == "task_status_candidate" && task.AgentTaskStatus != TaskAgentStatusPending {
			log.Printf("lark task agent %s skip %s task=%s types=%v: agent_task_status=%d", bot.Name, kind, task.GUID, ev.EventTypes, task.AgentTaskStatus)
			return
		}
	}

	ownerOpenID := g.Config().OwnerOpenID
	allowed, isOwner := bot.AllowsTaskUser(task.Creator.ID, ownerOpenID)
	if !allowed {
		g.commentTaskDeniedOnce(ctx, tc, bot, task.GUID, task.Creator.ID)
		return
	}
	if !isOwner {
		if err := g.checkTaskExternalQuota(bot, task.Creator.ID); err != nil {
			g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Task rate or concurrency limit reached. Please try again later."))
			return
		}
	}
	if kind != "task_reminder_fire" {
		if fresh, err := g.host.MarkEvent(bot.ID, "task_create:"+ev.TaskGUID); err == nil && !fresh {
			return
		}
	}
	log.Printf("lark task agent %s dispatch task=%s kind=%s types=%v status=%d", bot.Name, task.GUID, kind, ev.EventTypes, task.AgentTaskStatus)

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
	attPaths, attNotes := g.downloadTaskAttachments(ctx, tc, bot.Profile, task.Attachments)

	effOwner := isOwner
	var prevOwn map[string]bool
	if ts, ok := g.taskRunStore(); ok {
		if prevRun, rerr := ts.GetTaskRun(bot.ID, task.GUID); rerr == nil {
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
	}
	// 过滤未授权评论并检测既有外部白名单评论：防止提醒任务触发前的历史评论造成提示词注入或主人提权。
	promptComments := make([]TaskComment, 0, len(comments))
	for _, c := range comments {
		if strings.EqualFold(c.Creator.Type, "app") || prevOwn[c.ID] {
			promptComments = append(promptComments, c)
			continue
		}
		cAllowed, cIsOwner := bot.AllowsTaskUser(c.Creator.ID, ownerOpenID)
		if !cAllowed {
			continue
		}
		if !cIsOwner {
			effOwner = false
		}
		promptComments = append(promptComments, c)
	}

	prompt := buildTaskDispatchPrompt(task, subtasks, promptComments, attNotes, kind)
	effBot := bot.EffectiveForTask(effOwner)
	titleHint := strings.TrimSpace(task.Summary)
	if titleHint == "" {
		titleHint = "Feishu Task " + shortTaskGUID(task.GUID)
	}
	binding, err := g.host.EnsureDiscussion(effBot, TaskChatID(task.GUID), "task", titleHint, effOwner)
	if err != nil {
		log.Printf("lark task agent %s ensure discussion for %s: %v", bot.Name, task.GUID, err)
		g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Failed to create Posse discussion for task: ")+truncateRunes(err.Error(), 200))
		return
	}
	if !binding.IsOwner {
		effOwner = false
	}

	metaHeader := fmt.Sprintf("[Feishu Task %s | guid=%s | creator=%s]", firstNonEmpty(task.TaskID, shortTaskGUID(task.GUID)), task.GUID, task.Creator.ID)
	execIDs, err := g.postTaskMessageToHost(binding, prompt, metaHeader, attPaths, effOwner, task.Creator.ID, "")
	if err != nil {
		log.Printf("lark task agent %s post message for %s: %v", bot.Name, task.GUID, err)
		g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Failed to dispatch Posse task execution: ")+truncateRunes(err.Error(), 200))
		return
	}
	execID := ""
	if len(execIDs) > 0 {
		execID = execIDs[0]
	}

	run := store.LarkTaskRun{
		BotID:         bot.ID,
		TaskGUID:      task.GUID,
		DiscussionKey: binding.DiscussionKey,
		CreatorOpenID: task.Creator.ID,
		Trust:         trustString(effOwner),
		State:         store.LarkTaskRunRunning,
		CurrentExecID: execID,
		ResultApplied: false,
	}
	if len(comments) > 0 {
		run.LastCommentID = latestCommentID(comments)
	}
	if bot.TaskAgent != nil && bot.TaskAgent.AckComment {
		if cid := g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Task received. Handing off to Posse Agent.")); cid != "" {
			run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
		}
	}
	g.saveTaskRun(run)
	g.patchTaskStatusBestEffort(ctx, tc, bot.Profile, task.GUID, TaskAgentStatusInProgress, tr("In progress"))
	if execID != "" {
		g.registerActiveTaskExec(bot, run, execID, !effOwner)
	}
}

func (g *Gateway) handleTaskCommentEvent(ctx context.Context, tc TaskClient, bot BotConfig, ev TaskEvent) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	comments, err := tc.ListTaskComments(cctx, bot.Profile, ev.TaskGUID)
	cancel()
	if err != nil {
		log.Printf("lark task agent %s list comments %s: %v", bot.Name, ev.TaskGUID, err)
		return
	}
	if len(comments) == 0 && ev.CommentID != "" {
		gctx, gcancel := context.WithTimeout(ctx, 10*time.Second)
		if c, cerr := tc.GetTaskComment(gctx, bot.Profile, ev.CommentID); cerr == nil && c.ID != "" {
			comments = []TaskComment{c}
		}
		gcancel()
	}
	if len(comments) == 0 {
		return
	}
	sort.SliceStable(comments, func(i, j int) bool {
		return comments[i].CreatedAt < comments[j].CreatedAt
	})

	var run store.LarkTaskRun
	hasRun := false
	if ts, ok := g.taskRunStore(); ok {
		if r, rerr := ts.GetTaskRun(bot.ID, ev.TaskGUID); rerr == nil {
			run = r
			hasRun = true
		}
	}
	ownSet := map[string]bool{}
	for _, id := range run.OwnCommentIDs {
		ownSet[id] = true
	}

	// 找到最新一条未处理的人类评论（跳过 app/bot 评论与 own_comment_ids 双保险防回环）。
	var target *TaskComment
	if ev.CommentID != "" {
		for i := range comments {
			if comments[i].ID == ev.CommentID {
				target = &comments[i]
				break
			}
		}
	}
	if target == nil {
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
	if fresh, err := g.host.MarkEvent(bot.ID, "task_comment:"+ev.TaskGUID+":"+target.ID); err == nil && !fresh {
		return
	}

	ownerOpenID := g.Config().OwnerOpenID
	allowed, isOwner := bot.AllowsTaskUser(target.Creator.ID, ownerOpenID)
	if !allowed {
		g.commentTaskDeniedOnce(ctx, tc, bot, ev.TaskGUID, target.Creator.ID)
		return
	}
	if !isOwner {
		if err := g.checkTaskExternalQuota(bot, target.Creator.ID); err != nil {
			g.postTaskNoticeComment(ctx, tc, bot, ev.TaskGUID, tr("Task rate or concurrency limit reached. Please try again later."))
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
	if task.AgentTaskStatus < TaskAgentStatusPending || task.AgentTaskStatus > TaskAgentStatusCompleted {
		return
	}

	// 场景 1：当前任务挂起等待 worker 提问（posse task ask）的回答 -> 精准调用 AnswerQuestion 续跑原 exec。
	if hasRun && run.State == store.LarkTaskRunWaitingHuman && run.PendingQuestionID != "" {
		// 主人高权限任务挂起等待人工答复时，按挂起提问所属执行的真实信任级 fail-closed 拦截所有外部评论，
		// 防止先降级 run.Trust 再代答劫持，或用非关联 ReplyToCommentID 跌落场景 2 清空 PendingQuestionID。
		if !isOwner {
			qSnap, qok := g.host.QuestionSnapshot(run.PendingQuestionID)
			eSnap, eok := g.host.ExecutionSnapshot(qSnap.Execution)
			if run.Trust == store.TrustOwner || !qok || qSnap.Execution == "" || !eok || !eSnap.IsExternal {
				if cid := g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Only the Posse owner can reply to this pending question.")); cid != "" {
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.LastCommentID = target.ID
				g.saveTaskRun(run)
				return
			}
		}
		isReplyToQuestion := run.QuestionCommentID == "" || target.ReplyToCommentID == "" || target.ReplyToCommentID == run.QuestionCommentID
		if isReplyToQuestion {
			qID := run.PendingQuestionID
			if aerr := g.host.AnswerQuestion(qID, strings.TrimSpace(target.Content)); aerr == nil {
				run.PendingQuestionID = ""
				run.LastCommentID = target.ID
				run.State = store.LarkTaskRunRunning
				g.saveTaskRun(run)
				g.patchTaskStatusBestEffort(ctx, tc, bot.Profile, task.GUID, TaskAgentStatusInProgress, tr("In progress"))
				return
			}
			// 若原 question 已失效则自然回落到新开一轮追问续跑。
		}
	}

	// 场景 2：native 模式待确认回复，或任务运行中/完成后的普通追问 -> 进入同一 Discussion 串行续跑。
	// 任务讨论一旦有外部用户参与，单调降级为外部信任，不得在同讨论内回升为主人高权限/文件交付。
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

	body := fmt.Sprintf("New Feishu task comment (Task: %s):\n%s", titleHint, strings.TrimSpace(target.Content))
	metaHeader := fmt.Sprintf("[Feishu Task Comment %s | guid=%s | comment=%s]", firstNonEmpty(task.TaskID, shortTaskGUID(task.GUID)), task.GUID, target.ID)
	execIDs, err := g.postTaskMessageToHost(binding, body, metaHeader, nil, effOwner, target.Creator.ID, "")
	if err != nil {
		log.Printf("lark task agent %s post comment followup %s: %v", bot.Name, task.GUID, err)
		g.postTaskNoticeComment(ctx, tc, bot, task.GUID, tr("Failed to dispatch follow-up comment: ")+truncateRunes(err.Error(), 200))
		return
	}
	execID := ""
	if len(execIDs) > 0 {
		execID = execIDs[0]
	}

	if !hasRun {
		run = store.LarkTaskRun{
			BotID:         bot.ID,
			TaskGUID:      task.GUID,
			DiscussionKey: binding.DiscussionKey,
			CreatorOpenID: firstNonEmpty(task.Creator.ID, target.Creator.ID),
			Trust:         trustString(effOwner),
		}
	} else {
		run.Trust = trustString(effOwner)
	}
	run.DiscussionKey = binding.DiscussionKey
	run.State = store.LarkTaskRunRunning
	run.PendingQuestionID = ""
	run.LastCommentID = target.ID
	run.CurrentExecID = execID
	run.ResultApplied = false
	g.saveTaskRun(run)
	g.patchTaskStatusBestEffort(ctx, tc, bot.Profile, task.GUID, TaskAgentStatusInProgress, tr("In progress"))
	if execID != "" {
		g.registerActiveTaskExec(bot, run, execID, !effOwner)
	}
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
	unlock := g.lockTaskGUID(bot.ID, taskGUID)
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var b strings.Builder
	b.WriteString(tr("Confirmation required:") + "\n")
	b.WriteString(strings.TrimSpace(question))
	if len(choices) > 0 {
		b.WriteString("\n\n" + tr("Options:"))
		for i, ch := range choices {
			fmt.Fprintf(&b, "\n%d. %s", i+1, strings.TrimSpace(ch))
		}
		if multi {
			b.WriteString("\n(" + tr("Multiple selections allowed; reply with a comment on this task") + ")")
		} else {
			b.WriteString("\n(" + tr("Reply with a comment on this task to choose") + ")")
		}
	} else {
		b.WriteString("\n\n(" + tr("Reply with a comment on this task to continue") + ")")
	}

	cid, err := tc.CreateTaskComment(ctx, bot.Profile, taskGUID, b.String())
	if err != nil {
		log.Printf("lark task agent %s write question comment for %s: %v", bot.Name, taskGUID, err)
	}
	g.patchTaskStatusBestEffort(ctx, tc, bot.Profile, taskGUID, TaskAgentStatusWaitingHuman, tr("Waiting for confirmation"))

	run := g.loadOrInitTaskRun(bot.ID, taskGUID, discKey, execID, binding.IsOwner)
	run.State = store.LarkTaskRunWaitingHuman
	run.PendingQuestionID = questionID
	if cid != "" {
		run.QuestionCommentID = cid
		run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
	}
	g.saveTaskRun(run)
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
	run, err := ts.GetTaskRunByDiscussion(snap.Discussion)
	if err != nil || run.PendingQuestionID != questionID {
		return false
	}
	bot, ok := g.botByID(run.BotID)
	if !ok || !bot.Enabled || !bot.TaskAgentEnabled() {
		return true
	}
	unlock := g.lockTaskGUID(bot.ID, run.TaskGUID)
	defer unlock()

	run.PendingQuestionID = ""
	run.State = store.LarkTaskRunRunning
	g.saveTaskRun(run)
	if tc, ok := g.taskClient(); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		g.patchTaskStatusBestEffort(ctx, tc, bot.Profile, run.TaskGUID, TaskAgentStatusInProgress, tr("In progress"))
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
	// 先刷出本轮剩余执行步骤并移除进度跟踪；同时用持久化 ExecutionSnapshot 兜底执行级信任标记，
	// 防止 tickTaskProgress 抢先移除内存项或常驻进程重启后丢失 isExternalExec。
	isExternalExec := false
	if ae := g.removeActiveTaskExec(execID); ae != nil {
		isExternalExec = ae.isExternal
		fctx, fcancel := context.WithTimeout(context.Background(), 10*time.Second)
		g.flushActiveTaskSteps(fctx, tc, ae, true)
		fcancel()
	}
	if !isExternalExec && execID != "" {
		if snap, ok := g.host.ExecutionSnapshot(execID); ok && snap.IsExternal {
			isExternalExec = true
		}
	}

	unlock := g.lockTaskGUID(bot.ID, taskGUID)
	defer unlock()

	run := g.loadOrInitTaskRun(bot.ID, taskGUID, discKey, execID, binding.IsOwner)
	// 若同一任务已切到更新的 exec，旧 exec 终态不覆盖新轮次。
	if run.CurrentExecID != "" && execID != "" && run.CurrentExecID != execID {
		return
	}
	if run.ResultApplied && run.CurrentExecID == execID {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	cleanBody, spec, hasSpec := ParseTaskResultSpec(body)
	if outcome == "done" && hasSpec && spec.Status == "need_help" {
		qText := firstNonEmpty(spec.Question, cleanBody, tr("Additional input is required before continuing."))
		qKey := outputIdemKey(execID, "need_help", qText)
		if !slices.Contains(run.AppliedOutputKeys, qKey) {
			if cid, err := g.writeTaskCommentOrFallback(ctx, tc, bot.Profile, taskGUID, qText, "question"); err == nil {
				if cid != "" {
					run.QuestionCommentID = cid
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, qKey)
			}
		}
		g.patchTaskStatusBestEffort(ctx, tc, bot.Profile, taskGUID, TaskAgentStatusWaitingHuman, tr("Waiting for confirmation"))
		run.State = store.LarkTaskRunWaitingHuman
		run.PendingQuestionID = ""
		run.ResultApplied = true
		g.saveTaskRun(run)
		return
	}

	isSuccess := outcome == "done" && (!hasSpec || spec.Status != "failed")
	if isSuccess {
		// 1. 链接交付（text_deliveries）
		if len(spec.Links) > 0 {
			urls := make([]string, 0, len(spec.Links))
			for _, l := range spec.Links {
				urls = append(urls, l.URL)
			}
			lKey := outputIdemKey(execID, "links", strings.Join(urls, ","))
			if !slices.Contains(run.AppliedOutputKeys, lKey) {
				if err := tc.AppendTaskTextDeliveries(ctx, bot.Profile, taskGUID, urls); err != nil {
					log.Printf("lark task agent %s append text_deliveries %s: %v", bot.Name, taskGUID, err)
				} else {
					run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, lKey)
				}
			}
		}

		// 2. 文件交付（仅主人任务且显式开启 AllowFileDelivery 时允许，强校验工作区边界与黑名单）
		allowFileDelivery := run.Trust == store.TrustOwner && binding.IsOwner && !isExternalExec && bot.TaskAgent != nil && bot.TaskAgent.AllowFileDelivery
		if allowFileDelivery && len(spec.Files) > 0 {
			roots := g.allowedTaskDeliveryRoots(discKey, binding.WorkspaceID)
			for idx, rawPath := range spec.Files {
				fKey := outputIdemKey(execID, fmt.Sprintf("file:%d", idx), rawPath)
				if slices.Contains(run.AppliedOutputKeys, fKey) {
					continue
				}
				safePath, verr := ValidateTaskDeliveryFilePath(rawPath, roots)
				if verr != nil {
					log.Printf("lark task agent %s rejected file delivery %q: %v", bot.Name, rawPath, verr)
					continue
				}
				if uerr := tc.UploadTaskDelivery(ctx, bot.Profile, taskGUID, safePath); uerr != nil {
					log.Printf("lark task agent %s upload file delivery %q: %v", bot.Name, safePath, uerr)
					continue
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, fKey)
			}
		}

		// 3. 结果正文写入评论（超长自动转 .md 交付附件）
		replyText := strings.TrimSpace(cleanBody)
		if replyText == "" {
			replyText = tr("Task completed.")
		}
		replyText = redactTaskSensitiveText(replyText)
		cKey := outputIdemKey(execID, "reply", replyText)
		if !slices.Contains(run.AppliedOutputKeys, cKey) {
			if cid, err := g.writeTaskCommentOrFallback(ctx, tc, bot.Profile, taskGUID, replyText, "result"); err != nil {
				log.Printf("lark task agent %s write result comment %s: %v", bot.Name, taskGUID, err)
				run.LastError = err.Error()
			} else {
				if cid != "" {
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, cKey)
			}
		}
		run.State = store.LarkTaskRunDone
	} else {
		reason := strings.TrimSpace(cleanBody)
		if reason == "" {
			reason = outcome
		}
		reason = truncateRunes(redactTaskSensitiveText(reason), 400)
		errComment := fmt.Sprintf("%s (%s): %s", tr("Task execution did not complete"), outcome, reason)
		fKey := outputIdemKey(execID, "failure", errComment)
		if !slices.Contains(run.AppliedOutputKeys, fKey) {
			if cid, err := tc.CreateTaskComment(ctx, bot.Profile, taskGUID, errComment); err == nil {
				if cid != "" {
					run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				}
				run.AppliedOutputKeys = appendUniqueString(run.AppliedOutputKeys, fKey)
			}
		}
		run.State = store.LarkTaskRunFailed
		run.LastError = reason
	}

	g.patchTaskStatusBestEffort(ctx, tc, bot.Profile, taskGUID, TaskAgentStatusCompleted, tr("Completed"))
	run.PendingQuestionID = ""
	run.ResultApplied = true
	g.saveTaskRun(run)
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
	g.mu.Unlock()

	now := g.now()
	for _, ae := range items {
		if !ae.syncSteps {
			continue
		}
		snap, ok := g.host.ExecutionSnapshot(ae.execID)
		if !ok {
			continue
		}
		if !isActiveExecState(snap.State) {
			g.removeActiveTaskExec(ae.execID)
			continue
		}
		ae.mu.Lock()
		if ae.closed {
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
				Timestamp: now.UnixMilli(),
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
}

func (g *Gateway) flushActiveTaskSteps(ctx context.Context, tc TaskClient, ae *activeTaskExec, closing bool) {
	ae.mu.Lock()
	if closing {
		ae.closed = true
	}
	if len(ae.pendingSteps) == 0 || ae.stepCount >= maxTaskStepsPerRun {
		ae.pendingSteps = nil
		ae.mu.Unlock()
		return
	}
	remain := maxTaskStepsPerRun - ae.stepCount
	batch := ae.pendingSteps
	if len(batch) > remain {
		batch = batch[:remain]
	}
	ae.pendingSteps = nil
	ae.stepSeq++
	seq := ae.stepSeq
	ae.stepCount += len(batch)
	ae.lastFlushAt = g.now()
	ae.mu.Unlock()

	idem := outputIdemKey(ae.execID, fmt.Sprintf("steps:%d", seq), fmt.Sprintf("%d", len(batch)))
	if err := tc.AppendTaskSteps(ctx, ae.profile, ae.taskGUID, idem, batch); err != nil {
		log.Printf("lark task agent append steps %s: %v", ae.taskGUID, err)
	}
}

// reconcileTaskRunsOnReady 在任务事件长连接就绪或进程重启恢复后，补齐已完成但尚未回写或已丢失执行的运行态。
func (g *Gateway) reconcileTaskRunsOnReady(ctx context.Context, bot BotConfig) {
	ts, ok := g.taskRunStore()
	if !ok {
		return
	}
	runs, err := ts.ListTaskRunsByStates(bot.ID, store.LarkTaskRunReceived, store.LarkTaskRunRunning)
	if err != nil || len(runs) == 0 {
		return
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if run.ResultApplied {
			continue
		}
		if run.CurrentExecID == "" {
			continue
		}
		snap, exists := g.host.ExecutionSnapshot(run.CurrentExecID)
		if exists && isActiveExecState(snap.State) {
			g.registerActiveTaskExec(bot, run, run.CurrentExecID, run.Trust != store.TrustOwner)
			continue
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
			continue
		}
		reply, _ := g.host.ExecutionReply(run.CurrentExecID)
		g.onTaskExecFinished(run.DiscussionKey, run.CurrentExecID, snap.State, reply, binding, bot)
	}
}

func (g *Gateway) registerActiveTaskExec(bot BotConfig, run store.LarkTaskRun, execID string, isExternal bool) {
	if execID == "" {
		return
	}
	syncSteps := bot.TaskAgent == nil || bot.TaskAgent.EffectiveSyncSteps()
	ae := &activeTaskExec{
		botID:       bot.ID,
		profile:     bot.Profile,
		taskGUID:    run.TaskGUID,
		discKey:     run.DiscussionKey,
		execID:      execID,
		isExternal:  isExternal,
		syncSteps:   syncSteps,
		lastFlushAt: g.now(),
		stepSeq:     run.StepSeq,
		stepCount:   run.StepCount,
	}
	g.mu.Lock()
	if g.activeTaskExecs == nil {
		g.activeTaskExecs = map[string]*activeTaskExec{}
	}
	g.activeTaskExecs[execID] = ae
	g.mu.Unlock()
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

func (g *Gateway) writeTaskCommentOrFallback(ctx context.Context, tc TaskClient, profile, taskGUID, content, label string) (string, error) {
	if !ExceedsTaskCommentLimit(content) {
		return tc.CreateTaskComment(ctx, profile, taskGUID, content)
	}
	tmpDir, err := os.MkdirTemp("", "posse-task-delivery-*")
	if err != nil {
		return tc.CreateTaskComment(ctx, profile, taskGUID, truncateRunes(content, MaxTaskCommentRunes-60)+"\n\n("+tr("truncated")+")")
	}
	defer os.RemoveAll(tmpDir)
	name := fmt.Sprintf("posse-%s-%d.md", label, time.Now().Unix())
	mdPath := filepath.Join(tmpDir, name)
	if werr := os.WriteFile(mdPath, []byte(content), 0o600); werr == nil {
		if uerr := tc.UploadTaskDelivery(ctx, profile, taskGUID, mdPath); uerr == nil {
			notice := fmt.Sprintf("%s (%s)", tr("Reply exceeded the Feishu comment limit and was uploaded as a Markdown deliverable"), name)
			return tc.CreateTaskComment(ctx, profile, taskGUID, notice)
		}
	}
	return tc.CreateTaskComment(ctx, profile, taskGUID, truncateRunes(content, MaxTaskCommentRunes-60)+"\n\n("+tr("truncated")+")")
}

func (g *Gateway) downloadTaskAttachments(ctx context.Context, tc TaskClient, profile string, atts []TaskAttachment) ([]string, []string) {
	if len(atts) == 0 {
		return nil, nil
	}
	tmpDir, err := os.MkdirTemp("", "posse-task-att-*")
	if err != nil {
		return nil, []string{"failed to create attachment temp dir: " + err.Error()}
	}
	var paths, notes []string
	var totalBytes int64
	count := 0
	for _, att := range atts {
		if count >= MaxTaskAttachmentCount {
			notes = append(notes, fmt.Sprintf("attachment count exceeded limit (%d); remaining attachments skipped", MaxTaskAttachmentCount))
			break
		}
		if att.Size > 0 && totalBytes+att.Size > MaxTaskTotalAttachBytes {
			notes = append(notes, fmt.Sprintf("attachment %s skipped: total size exceeded 200MB limit", firstNonEmpty(att.Name, att.GUID)))
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		p, derr := tc.DownloadTaskAttachment(dctx, profile, att, tmpDir)
		cancel()
		if derr != nil {
			notes = append(notes, fmt.Sprintf("attachment %s not downloaded: %s", firstNonEmpty(att.Name, att.GUID), derr.Error()))
			continue
		}
		if st, serr := os.Stat(p); serr == nil {
			totalBytes += st.Size()
		}
		paths = append(paths, p)
		count++
	}
	if len(paths) == 0 {
		_ = os.RemoveAll(tmpDir)
	}
	return paths, notes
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

func (g *Gateway) commentTaskDeniedOnce(ctx context.Context, tc TaskClient, bot BotConfig, taskGUID, userID string) {
	key := "task_deny:" + taskGUID + ":" + strings.TrimSpace(userID)
	if fresh, err := g.host.MarkEvent(bot.ID, key); err == nil && !fresh {
		return
	}
	cid := g.postTaskNoticeComment(ctx, tc, bot, taskGUID, tr(taskDeniedCommentNotice))
	if cid != "" {
		if ts, ok := g.taskRunStore(); ok {
			if run, err := ts.GetTaskRun(bot.ID, taskGUID); err == nil {
				run.OwnCommentIDs = appendUniqueString(run.OwnCommentIDs, cid)
				_ = ts.SaveTaskRun(run)
			}
		}
	}
}

func (g *Gateway) postTaskNoticeComment(ctx context.Context, tc TaskClient, bot BotConfig, taskGUID, content string) string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cid, err := tc.CreateTaskComment(cctx, bot.Profile, taskGUID, content)
	if err != nil {
		log.Printf("lark task agent %s comment %s: %v", bot.Name, taskGUID, err)
		return ""
	}
	return cid
}

func (g *Gateway) patchTaskStatusBestEffort(ctx context.Context, tc TaskClient, profile, taskGUID string, status int, progress string) {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := tc.PatchTaskAgentStatus(pctx, profile, taskGUID, status, progress); err != nil {
		log.Printf("lark task agent patch status=%d task=%s: %v", status, taskGUID, err)
	}
}

func (g *Gateway) saveTaskRun(run store.LarkTaskRun) {
	if ts, ok := g.taskRunStore(); ok {
		if err := ts.SaveTaskRun(run); err != nil {
			log.Printf("lark task agent save run %s: %v", run.TaskGUID, err)
		}
	}
}

func (g *Gateway) loadOrInitTaskRun(botID, taskGUID, discKey, execID string, isOwner bool) store.LarkTaskRun {
	if ts, ok := g.taskRunStore(); ok {
		if r, err := ts.GetTaskRun(botID, taskGUID); err == nil {
			if r.DiscussionKey == "" {
				r.DiscussionKey = discKey
			}
			if r.CurrentExecID == "" {
				r.CurrentExecID = execID
			}
			return r
		}
	}
	return store.LarkTaskRun{
		BotID:         botID,
		TaskGUID:      taskGUID,
		DiscussionKey: discKey,
		Trust:         trustString(isOwner),
		State:         store.LarkTaskRunRunning,
		CurrentExecID: execID,
	}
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
