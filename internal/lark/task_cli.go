package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// 飞书任务智能体 agent_task_status 展示枚举值（仅传统模式经 tasks.patch 写回；受控模式禁写此字段）。
	TaskAgentStatusPending      = 1 // 待执行
	TaskAgentStatusInProgress   = 2 // 正在执行
	TaskAgentStatusWaitingHuman = 3 // 待确认
	TaskAgentStatusCompleted    = 4 // 执行完成

	// 飞书受控执行协议（Controlled Agent Execution）命令动作与结果枚举。
	TaskCommandActionStart = 1
	TaskCommandActionStop  = 2

	TaskCommandResultAccepted = 1
	TaskCommandResultRejected = 2

	// 飞书受控执行协议运行态枚举（POST /open-apis/task/v2/agent_task_execution/report_execution_state）。
	TaskExecStateRunning   = 1
	TaskExecStateBlocked   = 2
	TaskExecStateCompleted = 3
	TaskExecStateStopped   = 4
	TaskExecStateFailed    = 5

	// 固定受控回执相对路由（禁止从事件或模型输出拼接）。
	controlledCommandResultPath  = "/open-apis/task/v2/agent_task_execution/report_command_result"
	controlledExecutionStatePath = "/open-apis/task/v2/agent_task_execution/report_execution_state"

	// 飞书任务评论长度上限与附件下载/交付体积上限。
	MaxTaskCommentRunes     = 3000
	MaxTaskCommentBytes     = 10000
	MaxTaskAttachmentBytes  = 50 * 1024 * 1024
	MaxTaskAttachmentCount  = 20
	MaxTaskTotalAttachBytes = 200 * 1024 * 1024
)

// TaskExecStateName 将受控状态码转为稳定的持久化状态名。
func TaskExecStateName(state int) string {
	switch state {
	case TaskExecStateRunning:
		return "RUNNING"
	case TaskExecStateBlocked:
		return "BLOCKED"
	case TaskExecStateCompleted:
		return "COMPLETED"
	case TaskExecStateStopped:
		return "STOPPED"
	case TaskExecStateFailed:
		return "FAILED"
	default:
		return ""
	}
}

// TaskExecStateCode 将持久化状态名转回受控状态码。
func TaskExecStateCode(name string) (int, bool) {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "RUNNING":
		return TaskExecStateRunning, true
	case "BLOCKED":
		return TaskExecStateBlocked, true
	case "COMPLETED":
		return TaskExecStateCompleted, true
	case "STOPPED":
		return TaskExecStateStopped, true
	case "FAILED":
		return TaskExecStateFailed, true
	default:
		return 0, false
	}
}

// TaskWriteContext 绑定一次飞书写操作的目标任务与受控执行 ID。
// 若设置了 ExecutionID 且同时设置了 TaskGUID，写目标必须完全一致，防止跨任务错传 execution_id。
type TaskWriteContext struct {
	TaskGUID    string
	ExecutionID string
}

func (w TaskWriteContext) validateTarget(targetTaskGUID string) (string, error) {
	execID := strings.TrimSpace(w.ExecutionID)
	if execID == "" {
		return "", nil
	}
	boundGUID := strings.TrimSpace(w.TaskGUID)
	targetTaskGUID = strings.TrimSpace(targetTaskGUID)
	if boundGUID != "" && targetTaskGUID != "" && boundGUID != targetTaskGUID {
		return "", fmt.Errorf("controlled write target mismatch: bound=%s target=%s", boundGUID, targetTaskGUID)
	}
	return execID, nil
}

// TaskAgentInfo 是 register_agent 返回的已注册任务智能体元数据。
type TaskAgentInfo struct {
	AppID   string `json:"appId"`
	AppName string `json:"appName"`
}

// TaskMember 描述飞书任务成员或创建人。
type TaskMember struct {
	ID   string `json:"id"`
	Type string `json:"type"` // user | app
	Role string `json:"role,omitempty"`
	Name string `json:"name,omitempty"`
}

// TaskAttachment 描述飞书任务附件或交付附件元数据。
type TaskAttachment struct {
	GUID      string `json:"guid"`
	FileToken string `json:"file_token,omitempty"`
	Name      string `json:"name,omitempty"`
	Size      int64  `json:"size,omitempty"`
	URL       string `json:"url,omitempty"`
}

// TaskOriginReferResource 描述任务来源消息上下文。
type TaskOriginReferResource struct {
	Type          string `json:"type,omitempty"`
	ResourceID    string `json:"resource_id,omitempty"`
	SourceMessage *struct {
		MessageID string `json:"message_id,omitempty"`
		Content   string `json:"content,omitempty"`
	} `json:"source_message,omitempty"`
}

// TaskDetail 对应飞书 Task v2 GET /open-apis/task/v2/tasks/:task_guid 返回的核心字段。
type TaskDetail struct {
	GUID            string            `json:"guid"`
	TaskID          string            `json:"task_id,omitempty"`
	Summary         string            `json:"summary"`
	Description     string            `json:"description,omitempty"`
	Status          string            `json:"status,omitempty"` // todo | done
	AgentTaskStatus int               `json:"agent_task_status,omitempty"`
	ParentTaskGUID  string            `json:"parent_task_guid,omitempty"`
	RepeatRule      string            `json:"repeat_rule,omitempty"`
	URL             string            `json:"url,omitempty"`
	Creator         TaskMember        `json:"creator"`
	Members         []TaskMember      `json:"members,omitempty"`
	Reminders       []json.RawMessage `json:"reminders,omitempty"`
	Attachments     []TaskAttachment  `json:"attachments,omitempty"`
	TextDeliveries  []string          `json:"text_deliveries,omitempty"`
	Origin          *struct {
		ReferResources []TaskOriginReferResource `json:"refer_resources,omitempty"`
	} `json:"origin,omitempty"`
}

// TaskComment 对应飞书 Task v2 评论对象。
type TaskComment struct {
	ID               string     `json:"id"`
	Content          string     `json:"content"`
	Creator          TaskMember `json:"creator"`
	ReplyToCommentID string     `json:"reply_to_comment_id,omitempty"`
	CreatedAt        string     `json:"created_at,omitempty"`
	UpdatedAt        string     `json:"updated_at,omitempty"`
}

// TaskStep 对应 append_task_steps 的单条执行记录。
type TaskStep struct {
	Content   string `json:"content"`
	Quote     string `json:"quote,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

// TaskEvent 对应 task.task.update_user_access_v2 的归一化事件。
type TaskEvent struct {
	EventID     string
	TaskGUID    string
	EventTypes  []string
	CommentID   string
	ExecutionID string
	Action      string // START | STOP（空表示非受控命令事件）
	CreateTime  string
	AppID       string
}

// ParseTaskEvent 同时兼容 lark-cli 原生 V2 envelope 与扁平格式，安全提取事件字段；
// 若 envelope 与扁平的 task_guid / execution_id 相互冲突则拒绝。
func ParseTaskEvent(line []byte) (TaskEvent, bool) {
	var raw struct {
		Header struct {
			EventID    string `json:"event_id"`
			CreateTime string `json:"create_time"`
			AppID      string `json:"app_id"`
		} `json:"header"`
		Event struct {
			TaskGUID   string   `json:"task_guid"`
			EventTypes []string `json:"event_types"`
			CommentID  string   `json:"comment_id"`
			CommentID2 string   `json:"commentId"`
			Comment    *struct {
				ID string `json:"id"`
			} `json:"comment"`
			ExecutionID string `json:"execution_id"`
			Action      string `json:"action"`
		} `json:"event"`
		// 扁平回退字段
		EventID    string   `json:"event_id"`
		TaskGUID   string   `json:"task_guid"`
		EventTypes []string `json:"event_types"`
		CommentID  string   `json:"comment_id"`
		CommentID2 string   `json:"commentId"`
		Comment    *struct {
			ID string `json:"id"`
		} `json:"comment"`
		ExecutionID string `json:"execution_id"`
		Action      string `json:"action"`
		CreateTime  string `json:"create_time"`
		AppID       string `json:"app_id"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &raw); err != nil {
		return TaskEvent{}, false
	}
	// 防止畸形混拼载荷：envelope 与扁平同时给出但值冲突时直接拒收。
	if strings.TrimSpace(raw.Event.TaskGUID) != "" && strings.TrimSpace(raw.TaskGUID) != "" &&
		strings.TrimSpace(raw.Event.TaskGUID) != strings.TrimSpace(raw.TaskGUID) {
		return TaskEvent{}, false
	}
	if strings.TrimSpace(raw.Event.ExecutionID) != "" && strings.TrimSpace(raw.ExecutionID) != "" &&
		strings.TrimSpace(raw.Event.ExecutionID) != strings.TrimSpace(raw.ExecutionID) {
		return TaskEvent{}, false
	}

	evCommentID := firstNonEmpty(raw.Event.CommentID, raw.Event.CommentID2)
	if evCommentID == "" && raw.Event.Comment != nil {
		evCommentID = strings.TrimSpace(raw.Event.Comment.ID)
	}
	flatCommentID := firstNonEmpty(raw.CommentID, raw.CommentID2)
	if flatCommentID == "" && raw.Comment != nil {
		flatCommentID = strings.TrimSpace(raw.Comment.ID)
	}

	action := strings.TrimSpace(firstNonEmpty(raw.Event.Action, raw.Action))
	if action != "START" && action != "STOP" {
		action = ""
	}

	ev := TaskEvent{
		EventID:     strings.TrimSpace(firstNonEmpty(raw.Header.EventID, raw.EventID)),
		TaskGUID:    strings.TrimSpace(firstNonEmpty(raw.Event.TaskGUID, raw.TaskGUID)),
		CommentID:   strings.TrimSpace(firstNonEmpty(evCommentID, flatCommentID)),
		ExecutionID: strings.TrimSpace(firstNonEmpty(raw.Event.ExecutionID, raw.ExecutionID)),
		Action:      action,
		CreateTime:  strings.TrimSpace(firstNonEmpty(raw.Header.CreateTime, raw.CreateTime)),
		AppID:       strings.TrimSpace(firstNonEmpty(raw.Header.AppID, raw.AppID)),
	}
	types := raw.Event.EventTypes
	if len(types) == 0 {
		types = raw.EventTypes
	}
	seen := map[string]bool{}
	for _, t := range types {
		t = strings.TrimSpace(t)
		if t != "" && !seen[t] {
			seen[t] = true
			ev.EventTypes = append(ev.EventTypes, t)
		}
	}
	if ev.EventID == "" || ev.TaskGUID == "" {
		return TaskEvent{}, false
	}
	return ev, true
}

// TaskClient 抽象飞书 Task v2 智能体操作，由 CLIClient 实现并支持单测注入假实现。
type TaskClient interface {
	RegisterTaskAgent(ctx context.Context, profile string) (TaskAgentInfo, error)
	UnregisterTaskAgent(ctx context.Context, profile string) error
	UpdateTaskAgentProfile(ctx context.Context, profile, content string) error
	GetTask(ctx context.Context, profile, taskGUID string) (TaskDetail, error)
	ListTaskSubtasks(ctx context.Context, profile, taskGUID string) ([]TaskDetail, error)
	ListTaskComments(ctx context.Context, profile, taskGUID string) ([]TaskComment, error)
	GetTaskComment(ctx context.Context, profile, commentID string) (TaskComment, error)
	DownloadTaskAttachment(ctx context.Context, profile string, att TaskAttachment, outDir string) (string, error)
	PatchTaskAgentStatus(ctx context.Context, profile, taskGUID string, status int, progress string, wctx TaskWriteContext) error
	PatchTaskProgress(ctx context.Context, profile, taskGUID, progress string, wctx TaskWriteContext) error
	AppendTaskSteps(ctx context.Context, profile, taskGUID, idempotentKey string, steps []TaskStep, wctx TaskWriteContext) error
	CreateTaskComment(ctx context.Context, profile, taskGUID, content string, wctx TaskWriteContext) (string, error)
	AppendTaskTextDeliveries(ctx context.Context, profile, taskGUID string, urls []string, wctx TaskWriteContext) error
	UploadTaskDelivery(ctx context.Context, profile, taskGUID, filePath string, wctx TaskWriteContext) error
	ReportTaskCommandResult(ctx context.Context, profile, taskGUID, executionID string, action, result int, reason string) error
	ReportTaskExecutionState(ctx context.Context, profile, taskGUID, executionID string, state int, reason string) error
}

// CLIEnvelopeError 表示 lark-cli 返回的 ok=false 结构化业务错误（含缺失 scope 或事件预检链接）。
type CLIEnvelopeError struct {
	Type          string
	Subtype       string
	Code          int
	Message       string
	Hint          string
	MissingScopes []string
	ExitCode      int
}

func (e *CLIEnvelopeError) Error() string {
	if e.Message == "" {
		return "lark-cli returned ok=false"
	}
	if e.Code != 0 {
		if e.Hint != "" {
			return fmt.Sprintf("code %d: %s (%s)", e.Code, e.Message, e.Hint)
		}
		return fmt.Sprintf("code %d: %s", e.Code, e.Message)
	}
	if e.Hint != "" {
		return e.Message + " (" + e.Hint + ")"
	}
	return e.Message
}

func parseCLIEnvelope(raw []byte) (okVal bool, data json.RawMessage, envErr *CLIEnvelopeError, parsed bool) {
	trimmed := bytes.TrimSpace(raw)
	idx := bytes.IndexByte(trimmed, '{')
	if idx < 0 {
		return false, nil, nil, false
	}
	var env struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error *struct {
			Type          string   `json:"type"`
			Subtype       string   `json:"subtype"`
			Code          int      `json:"code"`
			Message       string   `json:"message"`
			Hint          string   `json:"hint"`
			MissingScopes []string `json:"missing_scopes"`
		} `json:"error"`
	}
	if err := json.Unmarshal(trimmed[idx:], &env); err != nil {
		return false, nil, nil, false
	}
	if !env.OK {
		if env.Error != nil {
			return false, nil, &CLIEnvelopeError{
				Type:          env.Error.Type,
				Subtype:       env.Error.Subtype,
				Code:          env.Error.Code,
				Message:       env.Error.Message,
				Hint:          env.Error.Hint,
				MissingScopes: env.Error.MissingScopes,
			}, true
		}
		return false, nil, &CLIEnvelopeError{Message: "lark-cli returned ok=false"}, true
	}
	return true, env.Data, nil, true
}

func (c *CLIClient) runEnvelopeJSON(ctx context.Context, profile, dir string, stdin []byte, dataOut any, args ...string) error {
	res := c.runDetailed(ctx, profile, dir, stdin, args...)
	if ctx.Err() != nil && res.err != nil {
		return ctx.Err()
	}
	// lark-cli 失败时可能将结构化错误输出到 stderr 或 stdout；非零退出绝不因 stdout 碰巧有 ok=true 而返回成功。
	if okVal, data, envErr, parsed := parseCLIEnvelope(res.stdout); parsed {
		if !okVal {
			envErr.ExitCode = res.exitCode
			return envErr
		}
		if res.err != nil || res.exitCode != 0 {
			if _, _, serrEnv, sparser := parseCLIEnvelope(res.stderr); sparser && serrEnv != nil {
				serrEnv.ExitCode = res.exitCode
				return serrEnv
			}
			msg := strings.TrimSpace(string(res.stderr))
			if msg == "" && res.err != nil {
				msg = res.err.Error()
			}
			return fmt.Errorf("lark-cli exited with code %d: %s", res.exitCode, truncateRunes(msg, 300))
		}
		if dataOut != nil && len(data) > 0 {
			if uerr := json.Unmarshal(data, dataOut); uerr != nil {
				return fmt.Errorf("decode lark-cli data: %w", uerr)
			}
		}
		return nil
	}
	if _, _, serrEnv, sparser := parseCLIEnvelope(res.stderr); sparser && serrEnv != nil {
		serrEnv.ExitCode = res.exitCode
		return serrEnv
	}
	if res.err != nil {
		msg := strings.TrimSpace(string(res.stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(res.stdout))
		}
		if msg != "" {
			return fmt.Errorf("lark-cli %s (exit %d): %s", strings.Join(args[:min(2, len(args))], " "), res.exitCode, truncateRunes(msg, 400))
		}
		return res.err
	}
	return errors.New("unexpected empty or non-JSON response from lark-cli")
}

// isRetryableTaskCLIError 仅对明确可安全重试的瞬时网络/限流/5xx 错误返回 true，绝不重试业务 4xx 参数或权限错误。
func isRetryableTaskCLIError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var envErr *CLIEnvelopeError
	if errors.As(err, &envErr) {
		if len(envErr.MissingScopes) > 0 {
			return false
		}
		st := strings.ToLower(strings.TrimSpace(envErr.Subtype))
		if st == "invalid_parameters" || st == "permission_denied" || st == "forbidden" || st == "not_found" || st == "failed_precondition" || st == "unauthorized" {
			return false
		}
		if st == "rate_limited" || st == "too_many_requests" || st == "timeout" || st == "internal" || st == "unavailable" {
			return true
		}
		if envErr.Code == 1470500 || envErr.Code == 99991400 {
			return true
		}
		return false
	}
	low := strings.ToLower(err.Error())
	for _, tok := range []string{
		"connection reset", "broken pipe", "eof", "i/o timeout", "tls handshake timeout",
		"temporary failure", "too many requests", "http 429", "http 500", "http 502", "http 503", "http 504",
		"status 429", "status 500", "status 502", "status 503", "status 504", "econnreset", "etimedout",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

func retryTaskOp(ctx context.Context, op func() error) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			if lastErr != nil {
				return lastErr
			}
			return ctx.Err()
		}
		err := op()
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == 2 || !isRetryableTaskCLIError(err) {
			return err
		}
		delay := time.Duration(300*(1<<attempt)) * time.Millisecond
		select {
		case <-ctx.Done():
			return lastErr
		case <-time.After(delay):
		}
	}
	return lastErr
}

func (c *CLIClient) RegisterTaskAgent(ctx context.Context, profile string) (TaskAgentInfo, error) {
	var data struct {
		Agent struct {
			AppID   string `json:"app_id"`
			AppName string `json:"app_name"`
		} `json:"agent"`
	}
	err := c.runEnvelopeJSON(ctx, profile, "", nil, &data,
		"task", "agent", "register_agent", "--as", "bot", "--yes", "--format", "json")
	if err != nil {
		return TaskAgentInfo{}, err
	}
	return TaskAgentInfo{AppID: data.Agent.AppID, AppName: data.Agent.AppName}, nil
}

func (c *CLIClient) UnregisterTaskAgent(ctx context.Context, profile string) error {
	return c.runEnvelopeJSON(ctx, profile, "", nil, nil,
		"api", "POST", "/open-apis/task/v2/agent/unregister_agent",
		"--as", "bot", "--data", "{}", "--format", "json")
}

func (c *CLIClient) UpdateTaskAgentProfile(ctx context.Context, profile, content string) error {
	body, err := json.Marshal(map[string]string{"profile_content": content})
	if err != nil {
		return err
	}
	return c.runEnvelopeJSON(ctx, profile, "", body, nil,
		"task", "agent", "update_agent_profile", "--as", "bot", "--yes", "--data", "-", "--format", "json")
}

func (c *CLIClient) GetTask(ctx context.Context, profile, taskGUID string) (TaskDetail, error) {
	params, err := json.Marshal(map[string]string{"task_guid": strings.TrimSpace(taskGUID), "user_id_type": "open_id"})
	if err != nil {
		return TaskDetail{}, err
	}
	var data struct {
		Task TaskDetail `json:"task"`
	}
	err = retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", nil, &data,
			"task", "tasks", "get", "--as", "bot", "--params", string(params), "--format", "json")
	})
	if err != nil {
		return TaskDetail{}, err
	}
	if data.Task.GUID == "" {
		data.Task.GUID = strings.TrimSpace(taskGUID)
	}
	return data.Task, nil
}

func (c *CLIClient) ListTaskSubtasks(ctx context.Context, profile, taskGUID string) ([]TaskDetail, error) {
	var all []TaskDetail
	pageToken := ""
	for range 10 {
		pm := map[string]any{
			"task_guid":    strings.TrimSpace(taskGUID),
			"user_id_type": "open_id",
			"page_size":    50,
		}
		if pageToken != "" {
			pm["page_token"] = pageToken
		}
		params, err := json.Marshal(pm)
		if err != nil {
			return nil, err
		}
		var data struct {
			Items     []TaskDetail `json:"items"`
			HasMore   bool         `json:"has_more"`
			PageToken string       `json:"page_token"`
		}
		if err := retryTaskOp(ctx, func() error {
			return c.runEnvelopeJSON(ctx, profile, "", nil, &data,
				"task", "subtasks", "list", "--as", "bot", "--params", string(params), "--format", "json")
		}); err != nil {
			return nil, err
		}
		all = append(all, data.Items...)
		if !data.HasMore || data.PageToken == "" {
			break
		}
		pageToken = data.PageToken
	}
	return all, nil
}

func (c *CLIClient) ListTaskComments(ctx context.Context, profile, taskGUID string) ([]TaskComment, error) {
	var all []TaskComment
	pageToken := ""
	for range 10 {
		pm := map[string]any{
			"resource_type": "task",
			"resource_id":   strings.TrimSpace(taskGUID),
			"user_id_type":  "open_id",
			"page_size":     50,
		}
		if pageToken != "" {
			pm["page_token"] = pageToken
		}
		params, err := json.Marshal(pm)
		if err != nil {
			return nil, err
		}
		var data struct {
			Items     []TaskComment `json:"items"`
			HasMore   bool          `json:"has_more"`
			PageToken string        `json:"page_token"`
		}
		if err := retryTaskOp(ctx, func() error {
			return c.runEnvelopeJSON(ctx, profile, "", nil, &data,
				"task", "comments", "list", "--as", "bot", "--params", string(params), "--format", "json")
		}); err != nil {
			return nil, err
		}
		all = append(all, data.Items...)
		if !data.HasMore || data.PageToken == "" {
			break
		}
		pageToken = data.PageToken
	}
	return all, nil
}

func (c *CLIClient) GetTaskComment(ctx context.Context, profile, commentID string) (TaskComment, error) {
	params, err := json.Marshal(map[string]string{"comment_id": strings.TrimSpace(commentID), "user_id_type": "open_id"})
	if err != nil {
		return TaskComment{}, err
	}
	var data struct {
		Comment TaskComment `json:"comment"`
	}
	if err := retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", nil, &data,
			"task", "comments", "get", "--as", "bot", "--params", string(params), "--format", "json")
	}); err != nil {
		return TaskComment{}, err
	}
	return data.Comment, nil
}

func (c *CLIClient) PatchTaskAgentStatus(ctx context.Context, profile, taskGUID string, status int, progress string, wctx TaskWriteContext) error {
	execID, err := wctx.validateTarget(taskGUID)
	if err != nil {
		return err
	}
	if execID != "" {
		return errors.New("controlled task must report execution state instead of patching agent_task_status")
	}
	taskObj := map[string]any{"agent_task_status": status}
	fields := []string{"agent_task_status"}
	if strings.TrimSpace(progress) != "" {
		taskObj["agent_task_progress"] = strings.TrimSpace(progress)
		fields = append(fields, "agent_task_progress")
	}
	payload := map[string]any{
		"task":          taskObj,
		"update_fields": fields,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	apiPath := "/open-apis/task/v2/tasks/" + url.PathEscape(strings.TrimSpace(taskGUID))
	return retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", body, nil,
			"api", "PATCH", apiPath, "--as", "bot", "--params", `{"user_id_type":"open_id"}`, "--data", "-", "--format", "json")
	})
}

// PatchTaskProgress 仅更新任务展示进度文案（agent_task_progress），受控与传统模式均可用。
func (c *CLIClient) PatchTaskProgress(ctx context.Context, profile, taskGUID, progress string, wctx TaskWriteContext) error {
	execID, err := wctx.validateTarget(taskGUID)
	if err != nil {
		return err
	}
	progress = strings.TrimSpace(progress)
	if progress == "" {
		return nil
	}
	payload := map[string]any{
		"task":          map[string]any{"agent_task_progress": progress},
		"update_fields": []string{"agent_task_progress"},
	}
	if execID != "" {
		payload["execution_id"] = execID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	apiPath := "/open-apis/task/v2/tasks/" + url.PathEscape(strings.TrimSpace(taskGUID))
	return retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", body, nil,
			"api", "PATCH", apiPath, "--as", "bot", "--params", `{"user_id_type":"open_id"}`, "--data", "-", "--format", "json")
	})
}

func (c *CLIClient) AppendTaskSteps(ctx context.Context, profile, taskGUID, idempotentKey string, steps []TaskStep, wctx TaskWriteContext) error {
	if len(steps) == 0 {
		return nil
	}
	execID, err := wctx.validateTarget(taskGUID)
	if err != nil {
		return err
	}
	// 对齐官方 @zhengqilin/aamp-feishu-bridge/dist/task/feishu.js：步骤时间戳按 Unix 秒发送。
	nowSec := time.Now().Unix()
	cleaned := make([]TaskStep, 0, len(steps))
	for _, st := range steps {
		content := truncateRunes(strings.TrimSpace(st.Content), 500)
		if content == "" {
			continue
		}
		quote := truncateRunes(strings.TrimSpace(st.Quote), 4000)
		ts := st.Timestamp
		if ts <= 0 {
			ts = nowSec
		} else if ts > 1_000_000_000_000 {
			// 兜底把误传的毫秒时间戳归一为秒，避免飞书前端显示异常年份。
			ts = ts / 1000
		}
		cleaned = append(cleaned, TaskStep{Content: content, Quote: quote, Timestamp: ts})
	}
	if len(cleaned) == 0 {
		return nil
	}
	payload := map[string]any{
		"task_guid":  strings.TrimSpace(taskGUID),
		"task_steps": cleaned,
	}
	if strings.TrimSpace(idempotentKey) != "" {
		payload["idempotent_key"] = strings.TrimSpace(idempotentKey)
	}
	if execID != "" {
		payload["execution_id"] = execID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", body, nil,
			"api", "POST", "/open-apis/task/v2/agent_task_step_info/append_task_steps",
			"--as", "bot", "--params", `{"user_id_type":"open_id"}`, "--data", "-", "--format", "json")
	})
}

func (c *CLIClient) CreateTaskComment(ctx context.Context, profile, taskGUID, content string, wctx TaskWriteContext) (string, error) {
	execID, err := wctx.validateTarget(taskGUID)
	if err != nil {
		return "", err
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return "", errors.New("comment content is empty")
	}
	payload := map[string]any{
		"resource_type": "task",
		"resource_id":   strings.TrimSpace(taskGUID),
		"content":       content,
	}
	if execID != "" {
		payload["execution_id"] = execID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	var data struct {
		Comment struct {
			ID string `json:"id"`
		} `json:"comment"`
	}
	// 评论创建无远端幂等键，不在连接中断/超时后盲目重试以防重复刷评。
	if err := c.runEnvelopeJSON(ctx, profile, "", body, &data,
		"api", "POST", "/open-apis/task/v2/comments",
		"--as", "bot", "--params", `{"user_id_type":"open_id"}`, "--data", "-", "--format", "json"); err != nil {
		return "", err
	}
	return strings.TrimSpace(data.Comment.ID), nil
}

func (c *CLIClient) AppendTaskTextDeliveries(ctx context.Context, profile, taskGUID string, urls []string, wctx TaskWriteContext) error {
	execID, err := wctx.validateTarget(taskGUID)
	if err != nil {
		return err
	}
	cleaned := make([]string, 0, len(urls))
	for _, u := range urls {
		if s := strings.TrimSpace(u); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	payload := map[string]any{
		"task":          map[string]any{"text_deliveries": cleaned},
		"update_fields": []string{"text_deliveries"},
	}
	if execID != "" {
		payload["execution_id"] = execID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	apiPath := "/open-apis/task/v2/tasks/" + url.PathEscape(strings.TrimSpace(taskGUID))
	return retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", body, nil,
			"api", "PATCH", apiPath, "--as", "bot", "--params", `{"user_id_type":"open_id"}`, "--data", "-", "--format", "json")
	})
}

// UploadTaskDelivery 使用 lark-cli api POST /open-apis/task/v2/attachments/upload 上传交付物，
// 并将 resource_type/resource_id/execution_id 以 multipart form fields 透传，兼容受控执行与任意受控目录。
func (c *CLIClient) UploadTaskDelivery(ctx context.Context, profile, taskGUID, filePath string, wctx TaskWriteContext) error {
	execID, err := wctx.validateTarget(taskGUID)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return err
	}
	dir := filepath.Dir(abs)
	base := filepath.Base(abs)
	fields := map[string]string{
		"resource_type": "task_delivery",
		"resource_id":   strings.TrimSpace(taskGUID),
	}
	if execID != "" {
		fields["execution_id"] = execID
	}
	fieldsJSON, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return c.runEnvelopeJSON(ctx, profile, dir, nil, nil,
		"api", "POST", "/open-apis/task/v2/attachments/upload",
		"--as", "bot",
		"--params", `{"user_id_type":"open_id"}`,
		"--data", string(fieldsJSON),
		"--file", "file="+base,
		"--format", "json")
}

// ReportTaskCommandResult 向飞书回报受控执行命令（START/STOP）的接收或拒绝结果。
func (c *CLIClient) ReportTaskCommandResult(ctx context.Context, profile, taskGUID, executionID string, action, result int, reason string) error {
	taskGUID = strings.TrimSpace(taskGUID)
	executionID = strings.TrimSpace(executionID)
	if taskGUID == "" || executionID == "" {
		return errors.New("controlled command feedback requires task_guid and execution_id")
	}
	if action != TaskCommandActionStart && action != TaskCommandActionStop {
		return fmt.Errorf("invalid controlled command action %d", action)
	}
	if result != TaskCommandResultAccepted && result != TaskCommandResultRejected {
		return fmt.Errorf("invalid controlled command result %d", result)
	}
	payload := map[string]any{
		"task_guid":    taskGUID,
		"execution_id": executionID,
		"action":       action,
		"result":       result,
	}
	if r := strings.TrimSpace(reason); r != "" {
		payload["reason"] = truncateTaskUTF8(r, 300, 900)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", body, nil,
			"api", "POST", controlledCommandResultPath, "--as", "bot", "--data", "-", "--format", "json")
	})
}

// ReportTaskExecutionState 向飞书回报受控执行的当前状态（RUNNING/BLOCKED/COMPLETED/STOPPED/FAILED）。
func (c *CLIClient) ReportTaskExecutionState(ctx context.Context, profile, taskGUID, executionID string, state int, reason string) error {
	taskGUID = strings.TrimSpace(taskGUID)
	executionID = strings.TrimSpace(executionID)
	if taskGUID == "" || executionID == "" {
		return errors.New("controlled execution state feedback requires task_guid and execution_id")
	}
	if TaskExecStateName(state) == "" {
		return fmt.Errorf("invalid controlled execution state %d", state)
	}
	payload := map[string]any{
		"task_guid":    taskGUID,
		"execution_id": executionID,
		"state":        state,
	}
	if r := strings.TrimSpace(reason); r != "" {
		payload["reason"] = truncateTaskUTF8(r, 300, 900)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", body, nil,
			"api", "POST", controlledExecutionStatePath, "--as", "bot", "--data", "-", "--format", "json")
	})
}

// DownloadTaskAttachment 获取飞书任务附件临时链接并安全下载到 outDir。
// 强制 HTTPS、飞书域白名单、禁止 userinfo/IP、校验每一跳重定向，并用 LimitReader 防体积溢出。
func (c *CLIClient) DownloadTaskAttachment(ctx context.Context, profile string, att TaskAttachment, outDir string) (string, error) {
	guid := strings.TrimSpace(att.GUID)
	if guid == "" {
		return "", errors.New("attachment guid is required")
	}
	if att.Size > MaxTaskAttachmentBytes {
		return "", fmt.Errorf("attachment %s exceeds size limit (%d bytes)", guid, att.Size)
	}
	var data struct {
		Attachment TaskAttachment `json:"attachment"`
	}
	apiPath := "/open-apis/task/v2/attachments/" + url.PathEscape(guid)
	if err := retryTaskOp(ctx, func() error {
		return c.runEnvelopeJSON(ctx, profile, "", nil, &data,
			"api", "GET", apiPath, "--as", "bot", "--params", `{"user_id_type":"open_id"}`, "--format", "json")
	}); err != nil {
		return "", err
	}
	dlURL := strings.TrimSpace(data.Attachment.URL)
	if dlURL == "" {
		return "", fmt.Errorf("attachment %s has no temporary download url", guid)
	}
	if err := ValidateFeishuAttachmentURL(dlURL); err != nil {
		return "", err
	}
	name := data.Attachment.Name
	if name == "" {
		name = att.Name
	}
	safeName := sanitizeTaskAttachmentFilename(guid, name)
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return "", err
	}
	dest := filepath.Join(outDir, safeName)

	httpClient := &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects while downloading attachment")
			}
			return ValidateFeishuAttachmentURL(req.URL.String())
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("download attachment %s: HTTP %d", guid, resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, MaxTaskAttachmentBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dest)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dest)
		return "", closeErr
	}
	if n > MaxTaskAttachmentBytes {
		_ = os.Remove(dest)
		return "", fmt.Errorf("attachment %s exceeded %d byte limit", guid, MaxTaskAttachmentBytes)
	}
	return dest, nil
}

var allowedFeishuAttachmentHostSuffixes = []string{
	".feishu.cn",
	".feishucdn.com",
	".larksuite.com",
	".larkoffice.com",
	".larkofficecdn.com",
	".bytecdn.cn",
}

// ValidateFeishuAttachmentURL 校验任务附件下载链接属于可信飞书 HTTPS 域名，防 SSRF。
func ValidateFeishuAttachmentURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid attachment url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("attachment url scheme %q not allowed (https required)", u.Scheme)
	}
	if u.User != nil {
		return errors.New("attachment url must not contain userinfo")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("attachment url missing host")
	}
	if net.ParseIP(host) != nil {
		return fmt.Errorf("attachment url ip literal %q not allowed", host)
	}
	for _, suf := range allowedFeishuAttachmentHostSuffixes {
		if strings.HasSuffix(host, suf) && len(host) > len(suf) {
			return nil
		}
	}
	return fmt.Errorf("attachment host %q is not in Feishu allowlist", host)
}

func sanitizeTaskAttachmentFilename(guid, rawName string) string {
	name := strings.TrimSpace(rawName)
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimLeft(strings.TrimSpace(b.String()), ".")
	if clean == "" || clean == "." || clean == ".." {
		clean = "attachment"
	}
	if utf8.RuneCountInString(clean) > 80 {
		ext := filepath.Ext(clean)
		stem := strings.TrimSuffix(clean, ext)
		clean = truncateRunes(stem, 70) + truncateRunes(ext, 10)
	}
	var gb strings.Builder
	for _, r := range strings.TrimSpace(guid) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			gb.WriteRune(r)
			if gb.Len() >= 8 {
				break
			}
		}
	}
	shortGUID := gb.String()
	if shortGUID == "" {
		shortGUID = "att"
	}
	return shortGUID + "-" + clean
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

// truncateTaskUTF8 同时按字符数与字节数安全截断 UTF-8 文本，防止多字节中文超过飞书 10000 字节上限。
func truncateTaskUTF8(s string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	runes := 0
	lastIdx := 0
	for idx, r := range s {
		rlen := utf8.RuneLen(r)
		if runes+1 > maxRunes || idx+rlen > maxBytes {
			return s[:lastIdx]
		}
		runes++
		lastIdx = idx + rlen
	}
	return s
}

// ExceedsTaskCommentLimit 报告评论正文是否超过飞书任务评论长度/字节上限（超限时需降级为 .md 交付附件）。
func ExceedsTaskCommentLimit(content string) bool {
	return utf8.RuneCountInString(content) > MaxTaskCommentRunes || len(content) > MaxTaskCommentBytes
}
