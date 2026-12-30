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
	// 飞书任务智能体 agent_task_status 枚举值。
	TaskAgentStatusPending      = 1 // 待执行
	TaskAgentStatusInProgress   = 2 // 正在执行
	TaskAgentStatusWaitingHuman = 3 // 待确认
	TaskAgentStatusCompleted    = 4 // 执行完成

	// 飞书任务评论长度上限与附件下载/交付体积上限。
	MaxTaskCommentRunes     = 3000
	MaxTaskCommentBytes     = 10000
	MaxTaskAttachmentBytes  = 50 * 1024 * 1024
	MaxTaskAttachmentCount  = 20
	MaxTaskTotalAttachBytes = 200 * 1024 * 1024
)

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
	EventID    string
	TaskGUID   string
	EventTypes []string
	CommentID  string
	CreateTime string
	AppID      string
}

// ParseTaskEvent 同时兼容 lark-cli 原生 V2 envelope 与扁平格式，安全提取事件字段。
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
		} `json:"event"`
		// 扁平回退字段
		EventID    string   `json:"event_id"`
		TaskGUID   string   `json:"task_guid"`
		EventTypes []string `json:"event_types"`
		CommentID  string   `json:"comment_id"`
		CreateTime string   `json:"create_time"`
		AppID      string   `json:"app_id"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &raw); err != nil {
		return TaskEvent{}, false
	}
	ev := TaskEvent{
		EventID:    firstNonEmpty(raw.Header.EventID, raw.EventID),
		TaskGUID:   firstNonEmpty(raw.Event.TaskGUID, raw.TaskGUID),
		CommentID:  firstNonEmpty(raw.Event.CommentID, raw.CommentID),
		CreateTime: firstNonEmpty(raw.Header.CreateTime, raw.CreateTime),
		AppID:      firstNonEmpty(raw.Header.AppID, raw.AppID),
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
	PatchTaskAgentStatus(ctx context.Context, profile, taskGUID string, status int, progress string) error
	AppendTaskSteps(ctx context.Context, profile, taskGUID, idempotentKey string, steps []TaskStep) error
	CreateTaskComment(ctx context.Context, profile, taskGUID, content string) (string, error)
	AppendTaskTextDeliveries(ctx context.Context, profile, taskGUID string, urls []string) error
	UploadTaskDelivery(ctx context.Context, profile, taskGUID, filePath string) error
}

// CLIEnvelopeError 表示 lark-cli 返回的 ok=false 结构化业务错误（含缺失 scope 或事件预检链接）。
type CLIEnvelopeError struct {
	Type          string
	Subtype       string
	Code          int
	Message       string
	Hint          string
	MissingScopes []string
}

func (e *CLIEnvelopeError) Error() string {
	if e.Message == "" {
		return "lark-cli returned ok=false"
	}
	if e.Hint != "" {
		return e.Message + " (" + e.Hint + ")"
	}
	return e.Message
}

func (c *CLIClient) runEnvelopeJSON(ctx context.Context, profile, dir string, stdin []byte, dataOut any, args ...string) error {
	raw, err := c.run(ctx, profile, dir, stdin, args...)
	// lark-cli 失败时也可能在 stdout 输出结构化 JSON，优先尝试解析以保留 error.type/hint。
	trimmed := bytes.TrimSpace(raw)
	if idx := bytes.IndexByte(trimmed, '{'); idx >= 0 {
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
		if jerr := json.Unmarshal(trimmed[idx:], &env); jerr == nil {
			if !env.OK {
				if env.Error != nil {
					return &CLIEnvelopeError{
						Type:          env.Error.Type,
						Subtype:       env.Error.Subtype,
						Code:          env.Error.Code,
						Message:       env.Error.Message,
						Hint:          env.Error.Hint,
						MissingScopes: env.Error.MissingScopes,
					}
				}
				if err != nil {
					return err
				}
				return errors.New("lark-cli returned ok=false")
			}
			if dataOut != nil && len(env.Data) > 0 {
				if uerr := json.Unmarshal(env.Data, dataOut); uerr != nil {
					return fmt.Errorf("decode lark-cli data: %w", uerr)
				}
			}
			return nil
		}
	}
	if err != nil {
		return err
	}
	return errors.New("unexpected empty or non-JSON response from lark-cli")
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
	if err := c.runEnvelopeJSON(ctx, profile, "", nil, &data,
		"task", "tasks", "get", "--as", "bot", "--params", string(params), "--format", "json"); err != nil {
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
		if err := c.runEnvelopeJSON(ctx, profile, "", nil, &data,
			"task", "subtasks", "list", "--as", "bot", "--params", string(params), "--format", "json"); err != nil {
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
		if err := c.runEnvelopeJSON(ctx, profile, "", nil, &data,
			"task", "comments", "list", "--as", "bot", "--params", string(params), "--format", "json"); err != nil {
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
	if err := c.runEnvelopeJSON(ctx, profile, "", nil, &data,
		"task", "comments", "get", "--as", "bot", "--params", string(params), "--format", "json"); err != nil {
		return TaskComment{}, err
	}
	return data.Comment, nil
}

func (c *CLIClient) PatchTaskAgentStatus(ctx context.Context, profile, taskGUID string, status int, progress string) error {
	params, err := json.Marshal(map[string]string{"task_guid": strings.TrimSpace(taskGUID), "user_id_type": "open_id"})
	if err != nil {
		return err
	}
	taskObj := map[string]any{"agent_task_status": status}
	fields := []string{"agent_task_status"}
	if strings.TrimSpace(progress) != "" {
		taskObj["agent_task_progress"] = strings.TrimSpace(progress)
		fields = append(fields, "agent_task_progress")
	}
	body, err := json.Marshal(map[string]any{
		"task":          taskObj,
		"update_fields": fields,
	})
	if err != nil {
		return err
	}
	return c.runEnvelopeJSON(ctx, profile, "", body, nil,
		"task", "tasks", "patch", "--as", "bot", "--params", string(params), "--data", "-", "--format", "json")
}

func (c *CLIClient) AppendTaskSteps(ctx context.Context, profile, taskGUID, idempotentKey string, steps []TaskStep) error {
	if len(steps) == 0 {
		return nil
	}
	nowMs := time.Now().UnixMilli()
	cleaned := make([]TaskStep, 0, len(steps))
	for _, st := range steps {
		content := truncateRunes(strings.TrimSpace(st.Content), 500)
		if content == "" {
			continue
		}
		quote := truncateRunes(strings.TrimSpace(st.Quote), 4000)
		ts := st.Timestamp
		if ts <= 0 {
			ts = nowMs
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
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.runEnvelopeJSON(ctx, profile, "", body, nil,
		"task", "agent_task_step_info", "append_task_steps", "--as", "bot", "--yes", "--data", "-", "--format", "json")
}

func (c *CLIClient) CreateTaskComment(ctx context.Context, profile, taskGUID, content string) (string, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", errors.New("comment content is empty")
	}
	body, err := json.Marshal(map[string]any{
		"resource_type": "task",
		"resource_id":   strings.TrimSpace(taskGUID),
		"content":       content,
	})
	if err != nil {
		return "", err
	}
	var data struct {
		Comment struct {
			ID string `json:"id"`
		} `json:"comment"`
	}
	if err := c.runEnvelopeJSON(ctx, profile, "", body, &data,
		"task", "comments", "create", "--as", "bot", "--data", "-", "--format", "json"); err != nil {
		return "", err
	}
	return strings.TrimSpace(data.Comment.ID), nil
}

func (c *CLIClient) AppendTaskTextDeliveries(ctx context.Context, profile, taskGUID string, urls []string) error {
	cleaned := make([]string, 0, len(urls))
	for _, u := range urls {
		if s := strings.TrimSpace(u); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	params, err := json.Marshal(map[string]string{"task_guid": strings.TrimSpace(taskGUID), "user_id_type": "open_id"})
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"task":          map[string]any{"text_deliveries": cleaned},
		"update_fields": []string{"text_deliveries"},
	})
	if err != nil {
		return err
	}
	return c.runEnvelopeJSON(ctx, profile, "", body, nil,
		"task", "tasks", "patch", "--as", "bot", "--params", string(params), "--data", "-", "--format", "json")
}

// UploadTaskDelivery 使用 lark-cli task +upload-attachment 上传交付物。
// lark-cli 对 --file 有内置路径白名单（当前工作目录 / /tmp / ~/files），
// 因此这里将子进程工作目录切到文件所在目录并传相对文件名，兼容任意工作区内的合规文件。
func (c *CLIClient) UploadTaskDelivery(ctx context.Context, profile, taskGUID, filePath string) error {
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return err
	}
	dir := filepath.Dir(abs)
	base := filepath.Base(abs)
	return c.runEnvelopeJSON(ctx, profile, dir, nil, nil,
		"task", "+upload-attachment", "--as", "bot",
		"--resource-type", "task_delivery",
		"--resource-id", strings.TrimSpace(taskGUID),
		"--file", base,
		"--format", "json")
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
	if err := c.runEnvelopeJSON(ctx, profile, "", nil, &data,
		"api", "GET", apiPath, "--as", "bot", "--params", `{"user_id_type":"open_id"}`, "--format", "json"); err != nil {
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
	shortGUID := strings.TrimSpace(guid)
	if len(shortGUID) > 8 {
		shortGUID = shortGUID[:8]
	}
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

// ExceedsTaskCommentLimit 报告评论正文是否超过飞书任务评论长度/字节上限（超限时需降级为 .md 交付附件）。
func ExceedsTaskCommentLimit(content string) bool {
	return utf8.RuneCountInString(content) > MaxTaskCommentRunes || len(content) > MaxTaskCommentBytes
}
