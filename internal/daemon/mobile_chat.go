package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/mobile"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	mobileTaskReportMaxBytes = 2 << 20 // 手机端任务报告 UTF-8 正文体积上限（2 MiB）
	mobileChatUploadSubdir   = "t"
)

// 编译期断言 mobileHost 完整实现手机端活跃会话队列与扩展接口。
var (
	_ mobile.SessionChatQueueProvider  = mobileHost{}
	_ mobile.SessionChatExtrasProvider = mobileHost{}
)

// SessionChatQueueWatch 原子返回指定终端的脱敏队列快照与下一次队列变更广播通道。
func (h mobileHost) SessionChatQueueWatch(terminalID string) (mobile.ChatQueueState, <-chan struct{}, bool) {
	s := h.d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return mobile.ChatQueueState{Items: []mobile.ChatQueueItem{}}, nil, false
	}
	// 先在 chatQueue.mu 外采样归属会话 ID，严格遵守锁序。
	curSID := h.d.terminalQueueSessionID(s)
	rawQ, ch := s.chatQueue.snapshotAndWatch()
	return h.d.sanitizeMobileChatQueueState(s.ID, curSID, rawQ), ch, true
}

// SessionChatQueueRPC 处理手机端活跃会话队列操作与设备隔离附件暂存上传。
func (h mobileHost) SessionChatQueueRPC(ctx context.Context, device, method string, raw json.RawMessage) (any, error) {
	if suffix, ok := strings.CutPrefix(method, "session.chat.upload."); ok {
		return h.d.mobileDiscUpload(ctx, device, "discussion.upload."+suffix, raw)
	}
	switch method {
	case "session.chat.queue.enqueue":
		return h.d.mobileSessionChatQueueEnqueue(ctx, device, raw)
	case "session.chat.queue.remove":
		return h.d.mobileSessionChatQueueRemove(ctx, raw)
	case "session.chat.queue.sendNow":
		return h.d.mobileSessionChatQueueSendNow(ctx, raw)
	case "session.chat.queue.resume":
		return h.d.mobileSessionChatQueueResume(ctx, raw)
	default:
		return nil, rpc.Errorf("method_not_found", "unknown method %s", method)
	}
}

// SessionChatTasksWatch 返回指定终端的多级 BFS 任务树脱敏快照与任务变更唤醒通道。
func (h mobileHost) SessionChatTasksWatch(ctx context.Context, terminalID, agentName, sessionID, transcriptPath string) (mobile.ChatTasksState, <-chan struct{}, bool) {
	s := h.d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return mobile.ChatTasksState{Items: []mobile.ChatTaskItem{}}, nil, false
	}
	// 先订阅任务变更通道再查库，消除读库与订阅之间的漏唤醒窗口。
	ch := h.d.taskChanged()
	raw := h.d.sessionChatTasksWithHint(ctx, s, agentName, sessionID, transcriptPath, nil)
	return sanitizeMobileChatTasksState(raw), ch, true
}

// SessionChatTodos 复用阶段 2A 的 s.taskScanMu + chatContextStamp 750ms 缓存返回实时 Todo 列表。
func (h mobileHost) SessionChatTodos(ctx context.Context, terminalID, agentName, sessionID, transcriptPath string) ([]history.TodoItem, bool) {
	s := h.d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return nil, false
	}
	todos := h.d.sessionChatTodosWithHint(ctx, s, agentName, sessionID, transcriptPath)
	if todos == nil {
		todos = []history.TodoItem{}
	}
	return todos, true
}

// SignChatMessages 为手机端消息中的 image-ref 签发安全句柄，并剥离宿主机目录路径。
func (h mobileHost) SignChatMessages(agentName, sessionID, transcriptPath string, msgs []history.ChatMessage) {
	if len(msgs) == 0 {
		return
	}
	h.d.signChatMessages(agentName, sessionID, transcriptPath, msgs)
	for mi := range msgs {
		for bi := range msgs[mi].Blocks {
			b := &msgs[mi].Blocks[bi]
			if b.Type != "image-ref" {
				continue
			}
			b.Embedded = nil
			if p := strings.TrimSpace(b.Path); p != "" && filepath.IsAbs(p) {
				b.Path = filepath.Base(p)
			}
		}
	}
}

// SessionChatImage 按已签发安全句柄读取会话或排队图片预览，严格校验会话/终端权限绑定。
func (h mobileHost) SessionChatImage(ctx context.Context, raw json.RawMessage) (rpc.SessionChatImageResult, error) {
	return h.d.mobileSessionChatImage(ctx, h, raw)
}

// SessionChatContext 获取活跃终端 / (agent, sessionId) / 离线机器人成员的真实上下文明细并剥离宿主机路径。
func (h mobileHost) SessionChatContext(ctx context.Context, raw json.RawMessage) (rpc.SessionChatContextResult, error) {
	return h.d.mobileSessionChatContext(ctx, h, raw)
}

// TaskShow 按 k_[0-9a-f]{8} 安全查询任务跳转元数据（绝不暴露 transcriptPath 或 report 宿主机路径）。
func (h mobileHost) TaskShow(ctx context.Context, taskID string) (mobile.TaskLookupResult, error) {
	return h.d.mobileTaskShow(ctx, taskID)
}

// TaskReportRead 按 k_[0-9a-f]{8} 安全读取任务 UTF-8 报告内容（拒绝符号链接、越界路径与超大文件）。
func (h mobileHost) TaskReportRead(ctx context.Context, taskID string) (mobile.TaskReportResult, error) {
	return h.d.mobileTaskReportRead(ctx, taskID)
}

func (d *Daemon) signQueueImageRef(terminalID, sessionID, path string) string {
	return d.signChatImageRef(chatImageRefPayload{
		V: 1,
		K: "disk",
		S: "queue:" + terminalID + ":" + sessionID,
		P: path,
	})
}

func (d *Daemon) sanitizeMobileChatQueueItem(terminalID, sessionID string, it rpc.SessionChatQueueItem) mobile.ChatQueueItem {
	rawText := it.RawText
	if rawText == "" && len(it.Attachments) == 0 {
		rawText = it.Text
	}
	caption := strings.TrimSpace(it.Caption)
	if caption == "" {
		caption = strings.TrimSpace(rawText)
	}
	out := mobile.ChatQueueItem{
		ID:          it.ID,
		Caption:     caption,
		RawText:     rawText,
		Cites:       slices.Clone(it.Cites),
		CreatedAtMs: it.CreatedAtMs,
	}
	if len(it.Attachments) > 0 {
		out.Attachments = make([]mobile.ChatQueueAttachment, 0, len(it.Attachments))
		for _, att := range it.Attachments {
			name := strings.TrimSpace(att.Name)
			if name == "" && att.Path != "" {
				name = filepath.Base(att.Path)
			}
			var imgRef string
			if att.IsImage && filepath.IsAbs(att.Path) {
				imgRef = d.signQueueImageRef(terminalID, sessionID, att.Path)
			}
			out.Attachments = append(out.Attachments, mobile.ChatQueueAttachment{
				Name:     name,
				IsImage:  att.IsImage,
				ImageRef: imgRef,
			})
		}
	}
	return out
}

func (d *Daemon) sanitizeMobileChatQueueState(terminalID, sessionID string, q rpc.SessionChatQueueState) mobile.ChatQueueState {
	items := make([]mobile.ChatQueueItem, 0, len(q.Items))
	for _, it := range q.Items {
		items = append(items, d.sanitizeMobileChatQueueItem(terminalID, sessionID, it))
	}
	return mobile.ChatQueueState{
		Paused:      q.Paused,
		PauseReason: q.PauseReason,
		PauseError:  q.PauseError,
		Items:       items,
	}
}

func (d *Daemon) sanitizeMobileChatQueueResult(terminalID, sessionID string, res rpc.SessionChatQueueResult) mobile.ChatQueueResult {
	out := mobile.ChatQueueResult{
		Terminal:     res.Terminal,
		ItemID:       res.ItemID,
		Deduplicated: res.Deduplicated,
		Queue:        d.sanitizeMobileChatQueueState(terminalID, sessionID, res.Queue),
	}
	if res.Removed != nil {
		rm := d.sanitizeMobileChatQueueItem(terminalID, sessionID, *res.Removed)
		out.Removed = &rm
	}
	return out
}

func sanitizeMobileChatTasksState(raw rpc.SessionChatTasksState) mobile.ChatTasksState {
	items := make([]mobile.ChatTaskItem, 0, len(raw.Items))
	for _, it := range raw.Items {
		item := mobile.ChatTaskItem{
			ID:          it.ID,
			Kind:        it.Kind,
			Status:      it.Status,
			Command:     it.Command,
			Description: it.Description,
			TerminalID:  it.TerminalID,
			ParentID:    it.ParentID,
			Depth:       it.Depth,
			Agent:       it.Agent,
			Summary:     it.Summary,
			HasReport:   strings.TrimSpace(it.Report) != "",
			StartedAtMs: it.StartedAtMs,
			EndedAtMs:   it.EndedAtMs,
		}
		if it.ExitCode != nil {
			code := *it.ExitCode
			item.ExitCode = &code
		}
		items = append(items, item)
	}
	return mobile.ChatTasksState{
		RunningCount: raw.RunningCount,
		Items:        items,
	}
}

type mobileChatQueueAttachIn struct {
	Staged   string  `json:"staged"`
	ImageRef string  `json:"imageRef"`
	Handle   string  `json:"handle"`
	Name     string  `json:"name"`
	IsImage  *bool   `json:"isImage"`
	Path     *string `json:"path"`
}

type mobileChatQueueEnqueueIn struct {
	Terminal          string                    `json:"terminal"`
	Text              string                    `json:"text"`
	Caption           string                    `json:"caption"`
	RawText           string                    `json:"rawText"`
	Cites             []string                  `json:"cites"`
	Attachments       []mobileChatQueueAttachIn `json:"attachments"`
	ExpectedSessionID string                    `json:"expectedSessionId"`
	RequestID         string                    `json:"requestId"`
}

func decodeMobileStrictObject(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "parameters must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
		}
		key, ok := ktok.(string)
		if !ok {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
		}
		if key == "path" || key == "transcriptPath" || key == "report" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "host file paths are not allowed")
		}
		if !allowed[key] {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown parameter %q", key)
		}
		if _, dup := fields[key]; dup {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "duplicate parameter %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameter %q", key)
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unexpected trailing data")
	}
	return fields, nil
}

func (d *Daemon) mobileSessionChatQueueEnqueue(ctx context.Context, device string, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		if _, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"text":              true,
			"caption":           true,
			"rawText":           true,
			"cites":             true,
			"attachments":       true,
			"expectedSessionId": true,
			"requestId":         true,
		}); err != nil {
			return nil, err
		}
		var in mobileChatQueueEnqueueIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.enqueue parameters")
		}
		tid := strings.TrimSpace(in.Terminal)
		if tid == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
		}
		reqID := strings.TrimSpace(in.RequestID)
		if len(reqID) > agent.MaxSendRequestIDLen {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "requestId too long")
		}
		if len(in.Attachments) > maxChatQueueAttachments {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "too many attachments (max %d)", maxChatQueueAttachments)
		}
		var stagedIDs []string
		for _, att := range in.Attachments {
			if att.Path != nil {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "chat queue attachments cannot specify host path")
			}
			staged := strings.TrimSpace(att.Staged)
			ref := cmp.Or(strings.TrimSpace(att.ImageRef), strings.TrimSpace(att.Handle))
			if (staged == "" && ref == "") || (staged != "" && ref != "") {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "chat queue attachment must specify staged upload or imageRef")
			}
			if staged != "" {
				stagedIDs = append(stagedIDs, staged)
			}
		}

		s := d.liveSession(tid)
		if s == nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
		}
		if err := d.mustRunning(s); err != nil {
			return nil, err
		}
		if d.liveTerminalAgent(s) == "" {
			return nil, rpc.Errorf(rpc.CodeConflict, "terminal has no active agent")
		}
		expectedSID := strings.TrimSpace(in.ExpectedSessionID)
		curSID := d.terminalQueueSessionID(s)
		if expectedSID != "" && curSID != expectedSID {
			return nil, rpc.Errorf(rpc.CodeConflict, "terminal session changed; refresh chat before queuing")
		}

		// 带 staged 附件的重试必须在 withMobileStages 前去重，避免首次成功清理暂存后重试误报 upload_expired。
		var mobileClaim *agent.SendDedupClaim
		forwardReqID := reqID
		if reqID != "" && len(stagedIDs) > 0 {
			forwardReqID = ""
			dedupKey := "mqueue:" + device + "\x00" + expectedSID + "\x00" + reqID
			digest := agent.SendPayloadDigest(struct {
				Terminal          string
				Text              string
				Caption           string
				RawText           string
				Cites             []string
				Attachments       []mobileChatQueueAttachIn
				ExpectedSessionID string
			}{s.ID, in.Text, in.Caption, in.RawText, in.Cites, in.Attachments, expectedSID})
			var cached any
			var hit bool
			var derr error
			mobileClaim, cached, hit, derr = d.sendDedup.Begin(opCtx, s.ID, dedupKey, digest)
			if derr != nil {
				if errors.Is(derr, agent.ErrSendRequestConflict) {
					return nil, rpc.Errorf(rpc.CodeConflict, "%v", derr)
				}
				return nil, derr
			}
			if hit {
				itemID, _ := cached.(string)
				return mobile.ChatQueueResult{
					Terminal:     s.ID,
					ItemID:       itemID,
					Deduplicated: true,
					Queue:        d.sanitizeMobileChatQueueState(s.ID, curSID, s.chatQueue.snapshot()),
				}, nil
			}
			defer mobileClaim.Abort()
		}

		resolveRefAtt := func(att mobileChatQueueAttachIn) (rpc.SessionChatQueueAttachment, error) {
			refStr := cmp.Or(strings.TrimSpace(att.ImageRef), strings.TrimSpace(att.Handle))
			ref, err := d.verifyChatImageRef(refStr)
			if err != nil {
				return rpc.SessionChatQueueAttachment{}, err
			}
			if ref.K != "disk" || !strings.HasPrefix(ref.S, "queue:") {
				return rpc.SessionChatQueueAttachment{}, rpc.Errorf(rpc.CodePermissionDenied, "invalid queue image handle")
			}
			refTID, refSID, _ := strings.Cut(strings.TrimPrefix(ref.S, "queue:"), ":")
			if refTID != s.ID || (refSID != "" && curSID != "" && refSID != curSID) {
				return rpc.SessionChatQueueAttachment{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to this session")
			}
			if err := verifyRegularNonSymlinkAttachment(ref.P, d.cfg.Home); err != nil {
				return rpc.SessionChatQueueAttachment{}, err
			}
			isImg := true
			if att.IsImage != nil {
				isImg = *att.IsImage
			}
			name := cmp.Or(safeFileName(att.Name), filepath.Base(ref.P))
			return rpc.SessionChatQueueAttachment{
				Path:    ref.P,
				Name:    name,
				IsImage: isImg,
			}, nil
		}

		runEnqueue := func(stagedFiles []discAttachIn) (any, error) {
			var createdDirs []string
			cleanupCreated := func() {
				for _, dir := range createdDirs {
					_ = os.RemoveAll(dir)
				}
			}
			atts := make([]rpc.SessionChatQueueAttachment, 0, len(in.Attachments))
			stageIdx := 0
			for _, att := range in.Attachments {
				if strings.TrimSpace(att.Staged) != "" {
					sf := stagedFiles[stageIdx]
					stageIdx++
					displayName := cmp.Or(safeFileName(att.Name), sf.Name)
					dstPath, subDir, isImg, err := d.materializeMobileChatAttachment(sf.Path, displayName, att.IsImage)
					if err != nil {
						cleanupCreated()
						return nil, err
					}
					createdDirs = append(createdDirs, subDir)
					atts = append(atts, rpc.SessionChatQueueAttachment{
						Path:    dstPath,
						Name:    cmp.Or(displayName, filepath.Base(dstPath)),
						IsImage: isImg,
					})
					continue
				}
				resolved, err := resolveRefAtt(att)
				if err != nil {
					cleanupCreated()
					return nil, err
				}
				atts = append(atts, resolved)
			}

			params := rpc.SessionChatQueueEnqueueParams{
				Terminal:          s.ID,
				Text:              in.Text,
				Caption:           in.Caption,
				RawText:           in.RawText,
				Cites:             in.Cites,
				Attachments:       atts,
				ExpectedSessionID: expectedSID,
				RequestID:         forwardReqID,
			}
			b, err := json.Marshal(params)
			if err != nil {
				cleanupCreated()
				return nil, err
			}
			resAny, err := d.sessionChatQueueEnqueue(opCtx, b)
			if err != nil {
				cleanupCreated()
				return nil, err
			}
			res := resAny.(rpc.SessionChatQueueResult)
			if res.Deduplicated {
				cleanupCreated()
			}
			if mobileClaim != nil {
				mobileClaim.Commit(res.ItemID)
			}
			return d.sanitizeMobileChatQueueResult(s.ID, d.terminalQueueSessionID(s), res), nil
		}

		if len(stagedIDs) > 0 {
			return d.withMobileStages(device, stagedIDs, runEnqueue)
		}
		return runEnqueue(nil)
	})
}

func verifyRegularNonSymlinkAttachment(path, posseHome string) error {
	if !filepath.IsAbs(path) {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid attachment path")
	}
	if chatImageSensitivePath(path, posseHome) {
		return rpc.Errorf(rpc.CodePermissionDenied, "attachment path is not allowed")
	}
	lst, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return rpc.Errorf(rpc.CodeNotFound, "attachment file not found")
		}
		return err
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		return rpc.Errorf(rpc.CodePermissionDenied, "attachment must be a regular file")
	}
	if lst.Size() > discMaxAttachSize {
		return rpc.Errorf(rpc.CodeBadRequest, "attachment exceeds maximum size")
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return rpc.Errorf(rpc.CodeNotFound, "attachment file not found")
	}
	if chatImageSensitivePath(realPath, posseHome) {
		return rpc.Errorf(rpc.CodePermissionDenied, "attachment path is not allowed")
	}
	return nil
}

func (d *Daemon) mobileChatUploadRoot() (string, error) {
	if strings.TrimSpace(d.cfg.Home) == "" {
		return os.TempDir(), nil
	}
	root := filepath.Join(d.cfg.Home, mobileChatUploadSubdir)
	if fi, err := os.Lstat(root); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", rpc.Errorf(rpc.CodeInternal, "mobile upload directory is not a regular directory")
		}
		return root, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	return root, nil
}

func randomShortHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sniffMobileImageExt(head []byte) (ext string, isImage bool) {
	switch {
	case bytes.HasPrefix(head, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return ".png", true
	case bytes.HasPrefix(head, []byte{0xff, 0xd8, 0xff}):
		return ".jpg", true
	case bytes.HasPrefix(head, []byte("GIF8")):
		return ".gif", true
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return ".webp", true
	default:
		return "", false
	}
}

// materializeMobileChatAttachment 校验暂存文件非符号链接且未超限，安全拷贝至 $POSSE_HOME/t/<short>/ 供排队发送。
func (d *Daemon) materializeMobileChatAttachment(srcPath, displayName string, isImageHint *bool) (dstPath, subDir string, isImage bool, err error) {
	lst, err := os.Lstat(srcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", false, rpc.Errorf("upload_expired", "chat upload expired; upload the file again")
		}
		return "", "", false, err
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		return "", "", false, rpc.Errorf(rpc.CodePermissionDenied, "staged attachment must be a regular file")
	}
	if lst.Size() > discMaxAttachSize {
		return "", "", false, rpc.Errorf(rpc.CodeBadRequest, "attachment exceeds maximum size")
	}
	f, _, err := openVerifiedRegularFile(srcPath, lst)
	if err != nil {
		return "", "", false, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, discMaxAttachSize+1))
	if err != nil {
		return "", "", false, err
	}
	if int64(len(data)) > discMaxAttachSize {
		return "", "", false, rpc.Errorf(rpc.CodeBadRequest, "attachment exceeds maximum size")
	}

	sniffExt, sniffImg := sniffMobileImageExt(data)
	if isImageHint != nil {
		isImage = *isImageHint
	} else {
		isImage = sniffImg
	}

	root, err := d.mobileChatUploadRoot()
	if err != nil {
		return "", "", false, err
	}
	for range 8 {
		cand := filepath.Join(root, "q_"+randomShortHex(4))
		if mkErr := os.Mkdir(cand, 0o700); mkErr == nil {
			subDir = cand
			break
		} else if !errors.Is(mkErr, os.ErrExist) {
			return "", "", false, mkErr
		}
	}
	if subDir == "" {
		return "", "", false, rpc.Errorf(rpc.CodeInternal, "failed to allocate upload directory")
	}
	fname := safeFileName(displayName)
	if fname == "" {
		if sniffExt != "" {
			fname = "image" + sniffExt
		} else {
			fname = "attachment.bin"
		}
	}
	candPath := filepath.Join(subDir, fname)
	if chatImageSensitivePath(candPath, d.cfg.Home) {
		fname = "m_" + fname
		candPath = filepath.Join(subDir, fname)
	}
	outFile, err := os.OpenFile(candPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.RemoveAll(subDir)
		return "", "", false, err
	}
	if _, err := outFile.Write(data); err != nil {
		outFile.Close()
		_ = os.RemoveAll(subDir)
		return "", "", false, err
	}
	if err := outFile.Close(); err != nil {
		_ = os.RemoveAll(subDir)
		return "", "", false, err
	}
	return filepath.Clean(candPath), subDir, isImage, nil
}

func (d *Daemon) mobileSessionChatQueueRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		if _, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"itemId":            true,
			"attachmentIndex":   true,
			"skipCleanup":       true,
			"expectedSessionId": true,
		}); err != nil {
			return nil, err
		}
		var p rpc.SessionChatQueueRemoveParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.remove parameters")
		}
		b, _ := json.Marshal(p)
		resAny, err := d.sessionChatQueueRemove(opCtx, b)
		if err != nil {
			return nil, err
		}
		res := resAny.(rpc.SessionChatQueueResult)
		curSID := d.terminalQueueSessionID(d.liveSession(res.Terminal))
		return d.sanitizeMobileChatQueueResult(res.Terminal, curSID, res), nil
	})
}

func (d *Daemon) mobileSessionChatQueueSendNow(ctx context.Context, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		if _, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"itemId":            true,
			"expectedSessionId": true,
		}); err != nil {
			return nil, err
		}
		var p rpc.SessionChatQueueSendNowParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.sendNow parameters")
		}
		b, _ := json.Marshal(p)
		resAny, err := d.sessionChatQueueSendNow(opCtx, b)
		if err != nil {
			return nil, err
		}
		res := resAny.(rpc.SessionChatQueueResult)
		curSID := d.terminalQueueSessionID(d.liveSession(res.Terminal))
		return d.sanitizeMobileChatQueueResult(res.Terminal, curSID, res), nil
	})
}

func (d *Daemon) mobileSessionChatQueueResume(ctx context.Context, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		if _, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"expectedSessionId": true,
		}); err != nil {
			return nil, err
		}
		var p rpc.SessionChatQueueResumeParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.resume parameters")
		}
		b, _ := json.Marshal(p)
		resAny, err := d.sessionChatQueueResume(opCtx, b)
		if err != nil {
			return nil, err
		}
		res := resAny.(rpc.SessionChatQueueResult)
		curSID := d.terminalQueueSessionID(d.liveSession(res.Terminal))
		return d.sanitizeMobileChatQueueResult(res.Terminal, curSID, res), nil
	})
}

func (d *Daemon) mobileSessionChatImage(ctx context.Context, h mobileHost, raw json.RawMessage) (rpc.SessionChatImageResult, error) {
	if _, err := decodeMobileStrictObject(raw, map[string]bool{
		"handle":    true,
		"ref":       true,
		"terminal":  true,
		"agent":     true,
		"sessionId": true,
		"maxPx":     true,
	}); err != nil {
		return rpc.SessionChatImageResult{}, err
	}
	var p struct {
		Handle    string `json:"handle"`
		Ref       string `json:"ref"`
		Terminal  string `json:"terminal"`
		Agent     string `json:"agent"`
		SessionID string `json:"sessionId"`
		MaxPx     int    `json:"maxPx"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.image parameters")
	}
	refStr := cmp.Or(strings.TrimSpace(p.Handle), strings.TrimSpace(p.Ref))
	if refStr == "" {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "image handle is required")
	}
	ref, err := d.verifyChatImageRef(refStr)
	if err != nil {
		return rpc.SessionChatImageResult{}, err
	}

	tid := strings.TrimSpace(p.Terminal)
	ag := agent.NormalizeName(p.Agent)
	sid := strings.TrimSpace(p.SessionID)
	if tid == "" && (ag == "" || sid == "") {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "terminal or agent and sessionId are required")
	}

	if strings.HasPrefix(ref.S, "queue:") {
		refTID, refSID, _ := strings.Cut(strings.TrimPrefix(ref.S, "queue:"), ":")
		if refTID == "" {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "invalid queue image scope")
		}
		if tid != "" {
			if tid != refTID {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to terminal %s", tid)
			}
			s := d.liveSession(tid)
			if s == nil || !s.Running() {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
			}
			if refSID != "" {
				if curSID := d.terminalQueueSessionID(s); curSID != "" && curSID != refSID {
					return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeConflict, "terminal session changed; reload chat")
				}
				if sid != "" && sid != refSID {
					return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to session %s", sid)
				}
			}
		} else {
			t := h.SessionTerminal(ag, sid)
			if t == nil || t.Info().ID != refTID || (refSID != "" && sid != refSID) {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not match active session")
			}
		}
		// 排队图片额外对叶子路径做 Lstat，拒绝符号链接替换。
		lst, lerr := os.Lstat(ref.P)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "chat image not found")
			}
			return rpc.SessionChatImageResult{}, lerr
		}
		if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "chat image target must be a regular file")
		}
	} else {
		refAg, refSID, ok := strings.Cut(ref.S, ":")
		if !ok || refAg == "" || refSID == "" {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "invalid image handle scope")
		}
		if tid != "" {
			s := d.liveSession(tid)
			if s == nil || !s.Running() {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
			}
			curAg, curSID, _ := d.terminalChatTarget(ctx, s, true)
			if curAg != refAg || curSID != refSID {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to terminal %s", tid)
			}
			if (ag != "" && ag != refAg) || (sid != "" && sid != refSID) {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not match session")
			}
		} else {
			if ag != refAg || sid != refSID {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to session %s", sid)
			}
		}
	}

	return d.readChatImageByRef(ctx, ref, p.MaxPx)
}

func (d *Daemon) mobileSessionChatContext(ctx context.Context, h mobileHost, raw json.RawMessage) (rpc.SessionChatContextResult, error) {
	if _, err := decodeMobileStrictObject(raw, map[string]bool{
		"terminal":   true,
		"agent":      true,
		"sessionId":  true,
		"discussion": true,
		"member":     true,
		"refresh":    true,
	}); err != nil {
		return rpc.SessionChatContextResult{}, err
	}
	var p struct {
		Terminal   string `json:"terminal"`
		Agent      string `json:"agent"`
		SessionID  string `json:"sessionId"`
		Discussion string `json:"discussion"`
		Member     string `json:"member"`
		Refresh    bool   `json:"refresh"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return rpc.SessionChatContextResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.context parameters")
	}
	tid := strings.TrimSpace(p.Terminal)
	ag := agent.NormalizeName(p.Agent)
	sid := strings.TrimSpace(p.SessionID)
	discSel := strings.TrimSpace(p.Discussion)
	memSel := strings.TrimSpace(p.Member)

	var res rpc.SessionChatContextResult
	switch {
	case tid != "" || discSel != "" || memSel != "":
		b, _ := json.Marshal(rpc.SessionChatContextParams{
			Terminal:   tid,
			Discussion: discSel,
			Member:     memSel,
			Refresh:    p.Refresh,
		})
		v, err := d.sessionChatContext(ctx, b)
		if err != nil {
			return rpc.SessionChatContextResult{}, err
		}
		res = v.(rpc.SessionChatContextResult)
	case ag != "" && sid != "":
		if live := h.SessionTerminal(ag, sid); live != nil {
			b, _ := json.Marshal(rpc.SessionChatContextParams{
				Terminal: live.Info().ID,
				Refresh:  p.Refresh,
			})
			v, err := d.sessionChatContext(ctx, b)
			if err != nil {
				return rpc.SessionChatContextResult{}, err
			}
			res = v.(rpc.SessionChatContextResult)
		} else {
			// 离线会话严格走 live=false 纯磁盘只读路径，绝不拉起 Claude CLI 子进程。
			resolvedPath := history.TranscriptPathIn(d.agentDataHome(), ag, sid, "")
			if resolvedPath == "" {
				if idx, ierr := d.historyIndex(); ierr == nil && idx != nil {
					qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
					hs, ferr := idx.FindAgentSession(qctx, ag, sid)
					cancel()
					if ferr == nil && hs.Path != "" {
						resolvedPath = hs.Path
					}
				}
			}
			if resolvedPath == "" {
				res = rpc.SessionChatContextResult{Agent: ag, SessionID: sid}
			} else {
				model := ""
				if liveMeta := history.ReadSessionLiveMeta(ag, resolvedPath); liveMeta.Model != "" {
					model = liveMeta.Model
				}
				res = d.computeSessionChatContext(ctx, "", false, ag, sid, "", resolvedPath, model, "", nil, history.ContextBreakdown{}, false)
			}
		}
	default:
		return rpc.SessionChatContextResult{}, rpc.Errorf(rpc.CodeBadRequest, "terminal, discussion/member, or agent and sessionId are required")
	}

	return sanitizeMobileChatContext(res), nil
}

func looksLikeHostPath(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if filepath.IsAbs(s) {
		return true
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "~\\") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return true
	}
	// Windows 盘符绝对路径（如 C:\... 或 C:/...）在 macOS 上 filepath.IsAbs 返回 false，显式兜底拦截。
	if len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	return false
}

// sanitizeMobileChatContext 深拷贝并剥离上下文明细中的所有宿主机路径，绝不原地修改 d.chatCtx 缓存。
func sanitizeMobileChatContext(in rpc.SessionChatContextResult) rpc.SessionChatContextResult {
	out := in
	if in.Percent != nil {
		v := *in.Percent
		out.Percent = &v
	}
	if len(in.Categories) > 0 {
		out.Categories = make([]rpc.SessionChatContextCategory, len(in.Categories))
		for i, cat := range in.Categories {
			cp := cat
			if cat.Percent != nil {
				v := *cat.Percent
				cp.Percent = &v
			}
			out.Categories[i] = cp
		}
	}
	if len(in.Sections) > 0 {
		out.Sections = make([]rpc.SessionChatContextSection, len(in.Sections))
		for i, sec := range in.Sections {
			cpSec := sec
			if len(sec.Items) > 0 {
				cpSec.Items = make([]rpc.SessionChatContextItem, len(sec.Items))
				for j, item := range sec.Items {
					cpItem := item
					if sec.ID == "memory_files" {
						if cpItem.Name != "" {
							cpItem.Name = filepath.Base(cpItem.Name)
						}
						cpItem.Detail = ""
					} else {
						if looksLikeHostPath(cpItem.Name) {
							cpItem.Name = filepath.Base(cpItem.Name)
						}
						if looksLikeHostPath(cpItem.Detail) {
							cpItem.Detail = ""
						}
					}
					if looksLikeHostPath(cpItem.Source) {
						cpItem.Source = ""
					}
					cpSec.Items[j] = cpItem
				}
			}
			out.Sections[i] = cpSec
		}
	}
	return out
}

func isValidDaemonTaskID(id string) bool {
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

func (d *Daemon) mobileTaskShow(ctx context.Context, taskID string) (mobile.TaskLookupResult, error) {
	taskID = strings.TrimSpace(taskID)
	if !isValidDaemonTaskID(taskID) {
		return mobile.TaskLookupResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid taskId")
	}
	if d.store == nil {
		return mobile.TaskLookupResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
	}
	t, err := d.store.Task(taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return mobile.TaskLookupResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
		}
		return mobile.TaskLookupResult{}, err
	}
	s := d.liveSession(t.Worker)
	workerRunning := s != nil && s.Running()

	worktreeID := ""
	if t.WorkspaceID != "" {
		if w, werr := d.store.Workspace(t.WorkspaceID); werr == nil && w.ProjectID != "" {
			worktreeID = w.ProjectID + "::" + w.ID
		}
	}
	nativeSID, _ := d.resolveTaskNativeSession(ctx, t)

	discKey := strings.TrimSpace(t.DiscussionID)
	if discKey == "" {
		if origin, oerr := d.store.TaskOrigin(t.ID); oerr == nil {
			discKey = strings.TrimSpace(origin.DiscussionKey)
		}
	}
	ag := agent.NormalizeName(t.Agent)
	if ag == "" && s != nil {
		ag = agent.NormalizeName(s.agentName())
	}

	var startedAtMs, endedAtMs int64
	if !t.CreatedAt.IsZero() {
		startedAtMs = t.CreatedAt.UnixMilli()
	}
	if t.EndedAt != nil && !t.EndedAt.IsZero() {
		endedAtMs = t.EndedAt.UnixMilli()
	}
	return mobile.TaskLookupResult{
		ID:              t.ID,
		Title:           t.Title,
		Status:          t.Status,
		Agent:           ag,
		Summary:         t.Summary,
		TerminalID:      t.Worker,
		WorktreeID:      worktreeID,
		WorkerRunning:   workerRunning,
		NativeSessionID: nativeSID,
		HasReport:       strings.TrimSpace(t.Report) != "",
		DiscussionKey:   discKey,
		StartedAtMs:     startedAtMs,
		EndedAtMs:       endedAtMs,
	}, nil
}

func (d *Daemon) mobileTaskReportRead(_ context.Context, taskID string) (mobile.TaskReportResult, error) {
	taskID = strings.TrimSpace(taskID)
	if !isValidDaemonTaskID(taskID) {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid taskId")
	}
	if d.store == nil {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
	}
	t, err := d.store.Task(taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
		}
		return mobile.TaskReportResult{}, err
	}
	rawReport := strings.TrimSpace(t.Report)
	if rawReport == "" {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task report not found")
	}

	var allowedRoots []string
	var wsPath string
	if w, werr := d.store.Workspace(t.WorkspaceID); werr == nil {
		if strings.TrimSpace(w.Path) != "" {
			wsPath = filepath.Clean(w.Path)
			allowedRoots = append(allowedRoots, wsPath)
		}
		if p, perr := d.store.FindProject(w.ProjectID); perr == nil && strings.TrimSpace(p.Path) != "" {
			allowedRoots = append(allowedRoots, filepath.Clean(p.Path))
		}
	} else if ps, perr := d.store.Projects(); perr == nil {
		// worktree 被删除后，允许读取登记项目根下 $POSSE_NOTES/tasks/<taskID>/ 的持久报告。
		for _, p := range ps {
			if strings.TrimSpace(p.Path) != "" {
				allowedRoots = append(allowedRoots, filepath.Join(notesDir(p), "tasks", t.ID))
			}
		}
	}
	discKey := strings.TrimSpace(t.DiscussionID)
	if discKey == "" {
		if origin, oerr := d.store.TaskOrigin(t.ID); oerr == nil {
			discKey = strings.TrimSpace(origin.DiscussionKey)
		}
	}
	if discKey != "" {
		if disc, derr := d.store.Discussion(discKey); derr == nil {
			if root := d.discProjectRoot(disc); strings.TrimSpace(root) != "" {
				allowedRoots = append(allowedRoots, filepath.Clean(root))
			}
		}
	}

	var reportPath string
	if filepath.IsAbs(rawReport) {
		reportPath = filepath.Clean(rawReport)
	} else if wsPath != "" {
		reportPath = filepath.Clean(filepath.Join(wsPath, rawReport))
	} else {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task report not found")
	}

	if chatImageSensitivePath(reportPath, d.cfg.Home) {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodePermissionDenied, "task report path is not allowed")
	}
	lst, err := os.Lstat(reportPath)
	if err != nil {
		if os.IsNotExist(err) {
			return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task report not found")
		}
		return mobile.TaskReportResult{}, err
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodePermissionDenied, "task report must be a regular file")
	}
	if lst.Size() > mobileTaskReportMaxBytes {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "task report exceeds size limit")
	}

	realReport, err := validateReportWithinRoots(reportPath, allowedRoots, d.cfg.Home)
	if err != nil {
		return mobile.TaskReportResult{}, err
	}
	f, openedFI, err := openVerifiedRegularFile(realReport, lst)
	if err != nil {
		return mobile.TaskReportResult{}, err
	}
	defer f.Close()
	if openedFI.Size() > mobileTaskReportMaxBytes {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "task report exceeds size limit")
	}
	data, err := io.ReadAll(io.LimitReader(f, mobileTaskReportMaxBytes+1))
	if err != nil {
		return mobile.TaskReportResult{}, err
	}
	if int64(len(data)) > mobileTaskReportMaxBytes {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "task report exceeds size limit")
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "task report is not valid UTF-8 text")
	}
	return mobile.TaskReportResult{
		TaskID:  t.ID,
		Name:    filepath.Base(reportPath),
		Content: string(data),
		Size:    int64(len(data)),
	}, nil
}

// validateReportWithinRoots 验证报告路径位于合法根目录内，且根下逐级目录与叶节点均无符号链接。
func validateReportWithinRoots(reportPath string, roots []string, posseHome string) (string, error) {
	realReport, err := filepath.EvalSymlinks(reportPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", rpc.Errorf(rpc.CodeNotFound, "task report not found")
		}
		return "", err
	}
	if chatImageSensitivePath(realReport, posseHome) {
		return "", rpc.Errorf(rpc.CodePermissionDenied, "task report path is not allowed")
	}
	isStrictlyInside := func(base, target string) (string, bool) {
		rel, rerr := filepath.Rel(base, target)
		if rerr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false
		}
		return rel, true
	}
	noSymlinkSegments := func(base, rel string) bool {
		cur := base
		for _, seg := range strings.Split(rel, string(filepath.Separator)) {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			fi, lerr := os.Lstat(cur)
			if lerr != nil || fi.Mode()&os.ModeSymlink != 0 {
				return false
			}
		}
		return true
	}
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		realRoot, rerr := filepath.EvalSymlinks(cleanRoot)
		if rerr != nil {
			continue
		}
		relReal, ok := isStrictlyInside(realRoot, realReport)
		if !ok {
			continue
		}
		if !noSymlinkSegments(realRoot, relReal) {
			return "", rpc.Errorf(rpc.CodePermissionDenied, "task report path contains symlink")
		}
		if relLex, okLex := isStrictlyInside(cleanRoot, reportPath); okLex {
			if !noSymlinkSegments(cleanRoot, relLex) {
				return "", rpc.Errorf(rpc.CodePermissionDenied, "task report path contains symlink")
			}
		}
		return realReport, nil
	}
	return "", rpc.Errorf(rpc.CodePermissionDenied, "task report is outside allowed workspace")
}
