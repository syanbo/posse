package mobile

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
)

const (
	capChatQueue  = "posse.chatQueue.v1"
	capChatExtras = "posse.chatExtras.v1"

	chatQueueRPCTimeout   = 30 * time.Second
	chatImageRPCTimeout   = 30 * time.Second
	chatContextRPCTimeout = 25 * time.Second
	taskLookupRPCTimeout  = 10 * time.Second
	taskReportRPCTimeout  = 15 * time.Second
	taskParamLimit        = 4 << 10
)

// ChatQueueAttachment 是手机端可见的排队消息附件元数据（绝不含宿主机本地路径）。
// 所有排队附件均签发排队专用 HMAC 句柄到 Handle（供召回编辑免重传复用）；
// 仅图片附件同步填入 ImageRef 供 session.chat.image 拉取缩略图。
type ChatQueueAttachment struct {
	Name     string `json:"name,omitempty"`
	IsImage  bool   `json:"isImage,omitempty"`
	Handle   string `json:"handle,omitempty"`
	ImageRef string `json:"imageRef,omitempty"`
}

// ChatQueueItem 是手机端可见的单条排队消息（绝不含嵌入宿主机路径的 text 字段）。
type ChatQueueItem struct {
	ID          string                `json:"id"`
	Caption     string                `json:"caption,omitempty"`
	RawText     string                `json:"rawText,omitempty"`
	Cites       []string              `json:"cites,omitempty"`
	Attachments []ChatQueueAttachment `json:"attachments,omitempty"`
	CreatedAtMs int64                 `json:"createdAtMs,omitempty"`
}

// ChatQueueState 是手机端可见的终端发送队列快照。
type ChatQueueState struct {
	Paused         bool            `json:"paused"`
	PauseReason    string          `json:"pauseReason,omitempty"`
	PauseError     string          `json:"pauseError,omitempty"`
	PauseErrorText string          `json:"pauseErrorText,omitempty"`
	Items          []ChatQueueItem `json:"items"`
}

// ChatQueueResult 是手机端 session.chat.queue.* 操作的统一响应。
type ChatQueueResult struct {
	Terminal     string         `json:"terminal"`
	ItemID       string         `json:"itemId,omitempty"`
	Removed      *ChatQueueItem `json:"removed,omitempty"`
	Deduplicated bool           `json:"deduplicated,omitempty"`
	Queue        ChatQueueState `json:"queue"`
}

// ChatTaskItem 是手机端可见的单个后台任务或派发树节点（绝不含宿主机 report 路径）。
type ChatTaskItem struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	Command     string `json:"command,omitempty"`
	Description string `json:"description,omitempty"`
	TerminalID  string `json:"terminalId,omitempty"`
	ParentID    string `json:"parentId,omitempty"`
	Depth       int    `json:"depth,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Summary     string `json:"summary,omitempty"`
	HasReport   bool   `json:"hasReport,omitempty"`
	StartedAtMs int64  `json:"startedAtMs,omitempty"`
	EndedAtMs   int64  `json:"endedAtMs,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
}

// ChatTasksState 是手机端可见的终端后台任务与多级派发树快照。
type ChatTasksState struct {
	RunningCount int            `json:"runningCount"`
	Items        []ChatTaskItem `json:"items"`
}

// TaskLookupResult 是手机端 task.show 安全查询结果（绝不含 transcriptPath 或 report 宿主机路径）。
type TaskLookupResult struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	Agent           string `json:"agent,omitempty"`
	Summary         string `json:"summary,omitempty"`
	TerminalID      string `json:"terminalId,omitempty"`
	WorktreeID      string `json:"worktreeId,omitempty"`
	WorkerRunning   bool   `json:"workerRunning"`
	NativeSessionID string `json:"nativeSessionId,omitempty"`
	HasReport       bool   `json:"hasReport"`
	DiscussionKey   string `json:"discussionKey,omitempty"`
	StartedAtMs     int64  `json:"startedAtMs,omitempty"`
	EndedAtMs       int64  `json:"endedAtMs,omitempty"`
}

// TaskReportResult 是手机端 task.report.read 的安全 UTF-8 报告内容响应。
type TaskReportResult struct {
	TaskID  string `json:"taskId"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Size    int64  `json:"size"`
}

// SessionChatQueueProvider 是可选宿主接口，向声明 posse.chatQueue.v1 的手机客户端暴露
// 活跃会话队列实时监听、队列操作与设备隔离附件暂存上传。
type SessionChatQueueProvider interface {
	SessionChatQueueWatch(terminalID string) (state ChatQueueState, changed <-chan struct{}, ok bool)
	SessionChatQueueRPC(ctx context.Context, device, method string, params json.RawMessage) (any, error)
}

// SessionChatImageProvider 是可选宿主接口，向手机客户端暴露按安全句柄读取会话/队列图片预览的能力。
type SessionChatImageProvider interface {
	SessionChatImage(ctx context.Context, params json.RawMessage) (rpc.SessionChatImageResult, error)
}

// SessionChatTranscriptResolver 是可选宿主接口，供常驻进程按权威 (agent, sessionId) 校验或反查会话转录路径，
// 防止客户端跨会话指定他人 transcriptPath 冒签图片句柄。
type SessionChatTranscriptResolver interface {
	ResolveChatTranscriptPath(ctx context.Context, agentName, sessionID, hintPath string) (string, bool)
}

// SessionChatExtrasProvider 是可选宿主接口，向声明 posse.chatExtras.v1 的手机客户端暴露
// 多级任务树、图片句柄签发、真实上下文明细以及正文 k_xxxxxxxx 任务跳转与报告安全读取。
type SessionChatExtrasProvider interface {
	SessionChatImageProvider
	SessionChatTasksWatch(ctx context.Context, terminalID, agentName, sessionID, transcriptPath string) (state ChatTasksState, changed <-chan struct{}, ok bool)
	SignChatMessages(agentName, sessionID, transcriptPath string, msgs []history.ChatMessage)
	SessionChatContext(ctx context.Context, params json.RawMessage) (rpc.SessionChatContextResult, error)
	TaskShow(ctx context.Context, taskID string) (TaskLookupResult, error)
	TaskReportRead(ctx context.Context, taskID string) (TaskReportResult, error)
}

// isValidMobileTaskID 严格匹配 k_[0-9a-f]{8}，拒绝路径字符与异常长度。
func isValidMobileTaskID(id string) bool {
	if len(id) != 10 || !strings.HasPrefix(id, "k_") {
		return false
	}
	for i := 2; i < len(id); i++ {
		ch := id[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

// stripRPCCodePrefix 剥离历史持久化的 "*rpc.Error" 前缀（如 "conflict: "），使 errtext.MessageIn 命中中文译文。
func stripRPCCodePrefix(msg string) string {
	code, rest, ok := strings.Cut(msg, ": ")
	if !ok || rest == "" {
		return msg
	}
	switch code {
	case rpc.CodeBadRequest, rpc.CodeNotFound, rpc.CodeConflict, rpc.CodeBusy,
		rpc.CodeInternal, rpc.CodeReadOnly, rpc.CodeRestarting, rpc.CodePermissionDenied,
		rpc.CodeOutcomeUnknown, "timeout", "bad_params", "invalid_params", "upload_expired":
		return rest
	}
	return msg
}

func normalizeQueueState(q ChatQueueState, lang errtext.Lang) ChatQueueState {
	if q.Items == nil {
		q.Items = []ChatQueueItem{}
	}
	if q.PauseError != "" {
		q.PauseError = stripRPCCodePrefix(q.PauseError)
		if q.PauseErrorText == "" {
			q.PauseErrorText = errtext.MessageIn(lang, q.PauseError)
		}
	}
	return q
}

func normalizeTasksState(st ChatTasksState) ChatTasksState {
	if st.Items == nil {
		st.Items = []ChatTaskItem{}
	}
	return st
}

func (c *conn) chatExtrasMethod(req request, p json.RawMessage) bool {
	switch req.Method {
	case "session.chat.queue.enqueue",
		"session.chat.queue.remove",
		"session.chat.queue.sendNow",
		"session.chat.queue.resume",
		"session.chat.upload.begin",
		"session.chat.upload.status",
		"session.chat.upload.chunk",
		"session.chat.upload.commit",
		"session.chat.upload.abort":
		qp, ok := c.srv.host.(SessionChatQueueProvider)
		if !ok || !c.hasCapability(capChatQueue) {
			c.failHigh(req.ID, "method_not_found", "Unknown method: "+req.Method)
			return true
		}
		c.async(req.ID, func() error {
			ctx, cancel := context.WithTimeout(c.ctx, chatQueueRPCTimeout)
			defer cancel()
			res, err := qp.SessionChatQueueRPC(ctx, c.deviceID, req.Method, p)
			if err == nil {
				if qr, ok := res.(ChatQueueResult); ok {
					qr.Queue = normalizeQueueState(qr.Queue, c.language())
					res = qr
				}
			}
			c.replyOrFail(req.ID, res, err)
			return nil
		})
		return true

	case "session.chat.image":
		ip, ok := c.srv.host.(SessionChatImageProvider)
		if !ok || (!c.hasCapability(capChatQueue) && !c.hasCapability(capChatExtras)) {
			c.failHigh(req.ID, "method_not_found", "Unknown method: "+req.Method)
			return true
		}
		c.async(req.ID, func() error {
			ctx, cancel := context.WithTimeout(c.ctx, chatImageRPCTimeout)
			defer cancel()
			img, err := ip.SessionChatImage(ctx, p)
			if err != nil {
				c.replyOrFail(req.ID, nil, err)
				return nil
			}
			c.replyBulk(req.ID, map[string]any{
				"content": img.Data,
				"mime":    img.Mime,
				"width":   img.Width,
				"height":  img.Height,
			}, nil)
			return nil
		})
		return true

	case "session.chat.context":
		ep, ok := c.srv.host.(SessionChatExtrasProvider)
		if !ok || !c.hasCapability(capChatExtras) {
			c.failHigh(req.ID, "method_not_found", "Unknown method: "+req.Method)
			return true
		}
		c.async(req.ID, func() error {
			release, err := c.acquireHostSlots(false)
			if err != nil {
				return err
			}
			defer release()
			ctx, cancel := context.WithTimeout(c.ctx, chatContextRPCTimeout)
			defer cancel()
			res, err := ep.SessionChatContext(ctx, p)
			c.replyOrFail(req.ID, res, err)
			return nil
		})
		return true

	case "task.show", "task.report.read":
		ep, ok := c.srv.host.(SessionChatExtrasProvider)
		if !ok || !c.hasCapability(capChatExtras) {
			c.failHigh(req.ID, "method_not_found", "Unknown method: "+req.Method)
			return true
		}
		if len(p) > taskParamLimit {
			c.failHigh(req.ID, "bad_params", "task parameters exceed size limit")
			return true
		}
		fields, validObj := parseStrictObject(p, map[string]bool{"taskId": true, "task": true})
		if !validObj {
			c.failHigh(req.ID, "bad_params", "invalid task parameters")
			return true
		}
		var taskID string
		if rawID, has := fields["taskId"]; has {
			if err := json.Unmarshal(rawID, &taskID); err != nil {
				c.failHigh(req.ID, "bad_params", "invalid taskId")
				return true
			}
		}
		if strings.TrimSpace(taskID) == "" {
			if rawID, has := fields["task"]; has {
				if err := json.Unmarshal(rawID, &taskID); err != nil {
					c.failHigh(req.ID, "bad_params", "invalid taskId")
					return true
				}
			}
		}
		taskID = strings.TrimSpace(taskID)
		if !isValidMobileTaskID(taskID) {
			c.failHigh(req.ID, "bad_params", "invalid taskId")
			return true
		}
		if req.Method == "task.show" {
			c.async(req.ID, func() error {
				ctx, cancel := context.WithTimeout(c.ctx, taskLookupRPCTimeout)
				defer cancel()
				res, err := ep.TaskShow(ctx, taskID)
				c.replyOrFail(req.ID, res, err)
				return nil
			})
			return true
		}
		c.async(req.ID, func() error {
			ctx, cancel := context.WithTimeout(c.ctx, taskReportRPCTimeout)
			defer cancel()
			res, err := ep.TaskReportRead(ctx, taskID)
			c.replyOrFail(req.ID, res, err)
			return nil
		})
		return true
	}
	return false
}
