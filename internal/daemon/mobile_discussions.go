package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"posse/internal/media"
	"posse/internal/rpc"
	"posse/internal/store"
)

// Discussions 只接手机用户的操作，worker 的上下文领取和汇报不经过这里。
func (h mobileHost) Discussions(ctx context.Context, device, method string, raw json.RawMessage) (any, error) {
	d := h.d
	var p map[string]json.RawMessage
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &p); err != nil || p == nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid discussion parameters")
	}
	delete(p, "caller")
	delete(p, "addrs")
	delete(p, "path") // 手机给的是图片字节，不能让它读这台电脑上的文件
	for _, wsKey := range []string{"workspace", "workspaceId"} {
		v, ok := p[wsKey]
		if !ok {
			continue
		}
		var sel string
		if json.Unmarshal(v, &sel) != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid discussion workspace")
		}
		if sel != "" {
			proj, id, ok := strings.Cut(sel, "::")
			w, err := d.store.Workspace(id)
			if !ok || err != nil || w.ProjectID != proj {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid discussion workspace")
			}
			p[wsKey], _ = json.Marshal(w.ID)
		}
	}
	marshal := func() json.RawMessage { b, _ := json.Marshal(p); return b }
	if strings.HasPrefix(method, "discussion.upload.") {
		return d.mobileDiscUpload(ctx, device, method, marshal())
	}
	if method == "discussion.report.read" {
		return d.mobileDiscReport(marshal())
	}
	if method == "discussion.attachment.read" {
		return d.mobileDiscAttachment(marshal())
	}
	if method == "discussion.attachment.thumb" {
		return d.mobileDiscThumb(marshal())
	}
	if method == "discussion.answer" {
		var answer discAnswerParams
		if err := json.Unmarshal(marshal(), &answer); err != nil {
			return nil, err
		}
		if q, e := d.store.QuestionByTaskMessage(answer.Question); e == nil {
			if _, e = d.ownExecSel(q.Execution); e != nil {
				return nil, e
			}
			if answer.ClientID != "" {
				if m, _, e := d.store.MessageByClientID(q.Discussion, answer.ClientID); e == nil && m.Question == answer.Question && m.Kind == store.DiscAnswer && m.Body == strings.TrimSpace(answer.Body) {
					return map[string]any{"answered": true}, nil
				}
			}
		}
	}
	if method == "discussion.post" {
		return d.mobileDiscPost(ctx, device, marshal())
	}
	if method == "discussion.queue.enqueue" {
		return d.mobileDiscQueueEnqueue(ctx, device, marshal())
	}
	reset := false
	if method == "discussion.show" {
		var q discShowParams
		if err := json.Unmarshal(marshal(), &q); err != nil {
			return nil, err
		}
		if q.Limit <= 0 {
			q.Limit = 50
		}
		q.Limit = min(q.Limit, 100)
		disc, err := d.discussion(q.Discussion)
		if err != nil {
			return nil, err
		}
		if q.Since > disc.Rev || q.Since > 0 && disc.Rev-q.Since > 100 {
			q.Since = 0
			reset = true
		}
		p["limit"], _ = json.Marshal(q.Limit)
		p["since"], _ = json.Marshal(q.Since)
	}
	handlers := d.mobileDiscussionHandlers()
	fn := handlers[method]
	if fn == nil {
		return nil, rpc.Errorf("method_not_found", "unknown method %s", method)
	}
	res, err := fn(ctx, marshal())
	if err != nil {
		return nil, err
	}
	trimSummaryLast := func(s *store.DiscussionSummary) {
		if s == nil || s.Last == nil {
			return
		}
		rs := []rune(s.Last.Body)
		s.Last.Body = string(rs[:min(200, len(rs))])
		s.Last.Attachments = nil
	}
	if method == "discussion.list" {
		m := res.(map[string]any)
		if items, ok := m["items"].([]store.DiscussionSummary); ok {
			for i := range items {
				trimSummaryLast(&items[i])
			}
		}
	}
	if method == "bot.chat.list" {
		m := res.(map[string]any)
		if items, ok := m["items"].([]botChatItem); ok {
			for i := range items {
				trimSummaryLast(items[i].DirectChat)
				for j := range items[i].Chats {
					trimSummaryLast(&items[i].Chats[j])
				}
				for j := range items[i].LarkGroups {
					trimSummaryLast(items[i].LarkGroups[j].Discussion)
				}
			}
		}
		if unassigned, ok := m["unassignedLark"].([]store.DiscussionSummary); ok {
			for i := range unassigned {
				trimSummaryLast(&unassigned[i])
			}
		}
	}
	// 只转换 ID 字段，不把本机路径或附件磁盘布局带给手机。
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var out any
	if err = json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	d.mobileDiscOutput(out)
	if reset {
		out.(map[string]any)["reset"] = true
	}
	return out, nil
}

// mobileDiscussionDirectMethods 列出在 Discussions 入口前置分支直接处理的手机讨论方法。
var mobileDiscussionDirectMethods = []string{
	"discussion.upload.begin",
	"discussion.upload.status",
	"discussion.upload.chunk",
	"discussion.upload.commit",
	"discussion.upload.abort",
	"discussion.report.read",
	"discussion.attachment.read",
	"discussion.attachment.thumb",
	"discussion.post",
	"discussion.queue.enqueue",
}

func (d *Daemon) mobileDiscussionHandlers() map[string]func(context.Context, json.RawMessage) (any, error) {
	return map[string]func(context.Context, json.RawMessage) (any, error){
		"discussion.list": d.discList, "discussion.show": d.discShow, "discussion.search": d.discSearch,
		"discussion.update": d.discUpdate, "discussion.archive": d.discArchive,
		"discussion.answer": d.discAnswer, "discussion.key": d.discKey, "discussion.cancel": d.discCancel,
		"discussion.stop": d.discStop, "discussion.retry": d.discRetry, "discussion.confirm": d.discConfirm,
		"discussion.isolate": d.discIsolate, "discussion.interrupt_prev": d.discInterruptPrev,
		"discussion.permission.decide": d.discPermissionDecideMobile, "discussion.queue.reorder": d.discQueueReorder,
		"discussion.queue.recall": d.discQueueRecall, "discussion.queue.remove": d.discQueueRemove,
		"discussion.queue.sendNow": d.discQueueSendNow, "discussion.queue.resume": d.discQueueResume,
		"discussion.member.update":  d.discMemberUpdate,
		"discussion.member.restart": d.discMemberRestart, "discussion.restart_session": d.discRestartSession,
		"discussion.profile.get": d.profileGet, "discussion.profile.set": d.profileSet, "discussion.profile.avatar": d.profileAvatar,
		"discussion.summary.clear": d.discSummaryClear, "discussion.execution.trace": d.discExecTrace,
		"bot.avatar":     d.botAvatar,
		"bot.memory.get": d.botMemoryGet, "bot.memory.set": d.botMemorySet,
		"bot.soul.get": d.botSoulGet, "bot.soul.set": d.botSoulSet,
		"lark.chat.sync.set": d.larkChatSyncSet,
		"bot.chat.list":      d.botChatList, "bot.chat.open": d.botChatOpen, "bot.chat.create": d.botChatCreate, "bot.chat.workspace": d.botChatWorkspace, "bot.chat.config": d.botChatConfig, "bot.chat.reset": d.botChatReset,
	}
}

func (d *Daemon) mobileDiscussionMethods() []string {
	handlers := d.mobileDiscussionHandlers()
	out := make([]string, 0, len(mobileDiscussionDirectMethods)+len(handlers))
	out = append(out, mobileDiscussionDirectMethods...)
	for name := range handlers {
		out = append(out, name)
	}
	return out
}

func (d *Daemon) mobileDiscOutput(v any) {
	wsByID := map[string]store.Workspace{}
	if ws, err := d.store.Workspaces(""); err == nil {
		for _, w := range ws {
			wsByID[w.ID] = w
		}
	}
	d.mobileDiscOutputKey(v, "", wsByID)
}

func (d *Daemon) mobileDiscOutputKey(v any, parentKey string, wsByID map[string]store.Workspace) {
	switch x := v.(type) {
	case []any:
		for _, child := range x {
			d.mobileDiscOutputKey(child, parentKey, wsByID)
		}
	case map[string]any:
		delete(x, "projectPath")
		delete(x, "nativeTranscriptPath")
		delete(x, "nativeCwd")
		delete(x, "transcriptPath")
		delete(x, "antigravityDir")
		delete(x, "antigravityDirs")
		if dir, ok := x["dir"].(string); ok && filepath.IsAbs(dir) {
			delete(x, "dir")
		}
		// 仅保留 deliverable/summary.files 里的相对工作区文件路径，其余对象（如附件磁盘路径）一律剥离 path。
		if p, ok := x["path"].(string); ok {
			if parentKey != "files" || filepath.IsAbs(p) {
				delete(x, "path")
			}
		}
		if ws, ok := x["workspace"].(string); ok && filepath.IsAbs(ws) {
			x["workspace"] = filepath.Base(ws)
		}
		if report, ok := x["report"].(string); ok && report != "" {
			x["hasReport"] = true
		}
		delete(x, "report")
		if id, ok := x["workspaceId"].(string); ok && id != "" {
			if w, ok := wsByID[id]; ok {
				x["workspaceId"] = w.ProjectID + "::" + w.ID
			} else if w, err := d.store.Workspace(id); err == nil {
				x["workspaceId"] = w.ProjectID + "::" + w.ID
			} else {
				x["workspaceId"] = ""
			}
		}
		for k, child := range x {
			d.mobileDiscOutputKey(child, k, wsByID)
		}
	}
}

func (d *Daemon) mobileDiscAttachment(raw json.RawMessage) (any, error) {
	var p struct {
		Discussion, Message, QueueID, RecalledToken, Attachment string
		Offset                                                  int64
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	f, a, err := d.mobileDiscAttachmentFile(p.Discussion, p.Message, p.QueueID, p.RecalledToken, p.Attachment)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if p.Offset < 0 || p.Offset > st.Size() {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid discussion attachment range")
	}
	buf := make([]byte, min(int64(1<<20), st.Size()-p.Offset))
	n, err := f.ReadAt(buf, p.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return map[string]any{"content": buf[:n], "size": st.Size(), "name": a.Name, "type": a.Type}, nil
}

// discThumbWidth 是手机消息里图片缩略图的宽：消息宽约 300pt，3 倍屏下够用。
const discThumbWidth = 720

// discThumbs 一次只解一张图：解码后的大图一张几十 MB，手机翻得快时常驻进程不该因此涨上去。
var discThumbs = make(chan struct{}, 1)

// mobileDiscThumb 给手机消息里的图片附件一张 JPEG 缩略图；先只读尺寸，像素过多的图不解。
func (d *Daemon) mobileDiscThumb(raw json.RawMessage) (any, error) {
	var p struct{ Discussion, Message, QueueID, RecalledToken, Attachment string }
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	f, _, err := d.mobileDiscAttachmentFile(p.Discussion, p.Message, p.QueueID, p.RecalledToken, p.Attachment)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "not an image")
	}
	if cfg.Width*cfg.Height > 24<<20 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "image is too large to preview")
	}
	discThumbs <- struct{}{}
	defer func() { <-discThumbs }()
	img, size, err := media.ScaledImageBytes(b, discThumbWidth)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "not an image")
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 82}); err != nil {
		return nil, err
	}
	return map[string]any{"content": out.Bytes(), "width": size.X, "height": size.Y}, nil
}

// mobileDiscAttachmentFile 打开讨论附件的文件：支持正式消息（message）、排队草稿（queueId）与 24h 召回租约（recalledToken），
// 只认附件目录里的普通文件，软链不能把读取导向目录外。
func (d *Daemon) mobileDiscAttachmentFile(discussion, message, queueID, recalledToken, attachment string) (*os.File, store.Attachment, error) {
	disc, err := d.discussion(discussion)
	if err != nil {
		return nil, store.Attachment{}, err
	}
	var atts []store.Attachment
	switch {
	case strings.TrimSpace(message) != "":
		msg, merr := d.store.DiscMessage(strings.TrimSpace(message))
		if merr != nil || msg.Discussion != disc.Key {
			return nil, store.Attachment{}, rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
		}
		atts = msg.Attachments
	case strings.TrimSpace(recalledToken) != "":
		// 优先匹配 recalledToken：召回响应同时含原 id 与 recalledToken，客户端双传时不误落入 queued 分支。
		q, qerr := d.store.DiscQueuedMessageByRecallToken(disc.Key, strings.TrimSpace(recalledToken))
		if qerr != nil || q.Discussion != disc.Key || q.State != store.DiscQueueStateRecalled ||
			q.RecalledAt == nil || discQueueNow().Sub(*q.RecalledAt) > store.DiscQueueRecallTTL {
			return nil, store.Attachment{}, rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
		}
		atts = q.Attachments
	case strings.TrimSpace(queueID) != "":
		q, qerr := d.store.DiscQueuedMessage(strings.TrimSpace(queueID))
		if qerr != nil || q.Discussion != disc.Key || q.State != store.DiscQueueStateQueued {
			return nil, store.Attachment{}, rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
		}
		atts = q.Attachments
	default:
		return nil, store.Attachment{}, rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
	}
	for _, a := range atts {
		if a.ID != attachment {
			continue
		}
		name, verr := d.validateDiscAttachmentOnDisk(disc, a)
		if verr != nil {
			return nil, a, verr
		}
		f, err := os.Open(name)
		if err != nil {
			return nil, a, err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() > discMaxAttachSize {
			f.Close()
			return nil, a, rpc.Errorf(rpc.CodeBadRequest, "invalid discussion attachment range")
		}
		return f, a, nil
	}
	return nil, store.Attachment{}, rpc.Errorf(rpc.CodeNotFound, "discussion attachment not found")
}

func (d *Daemon) mobileDiscReport(raw json.RawMessage) (any, error) {
	var p struct {
		Discussion, Message string
		Offset              int64
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	disc, err := d.discussion(p.Discussion)
	if err != nil {
		return nil, err
	}
	m, err := d.store.DiscMessage(p.Message)
	if err != nil || m.Discussion != disc.Key || m.Report == "" || !filepath.IsAbs(m.Report) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "discussion report not found")
	}
	f, err := os.Open(m.Report)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > discMaxAttachSize || p.Offset < 0 || p.Offset > st.Size() {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid discussion report range")
	}
	buf := make([]byte, min(int64(1<<20), st.Size()-p.Offset))
	n, err := f.ReadAt(buf, p.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return map[string]any{"content": buf[:n], "size": st.Size(), "name": filepath.Base(m.Report), "type": mime.TypeByExtension(filepath.Ext(m.Report))}, nil
}
