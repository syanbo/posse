package mobile

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"syscall"
	"time"

	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/host"
)

const (
	chatPoll    = 500 * time.Millisecond
	chatPollMax = 5 * time.Second
	statusEvery = 500 * time.Millisecond
)

type chatSub struct {
	Agent          string `json:"agent"`
	SessionID      string `json:"sessionId"`
	TranscriptPath string `json:"transcriptPath"`
	Limit          int    `json:"limit"`
	BeforeOffset   int64  `json:"beforeOffset"`
	SubscriptionID string `json:"subscriptionId"`
	Capabilities   struct {
		TranscriptPending int `json:"transcriptPending"`
	} `json:"capabilities"`
}

func (c *conn) readNativeChat(id string, p json.RawMessage) error {
	var a chatSub
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	page, err := history.ReadChatTail(a.Agent, a.SessionID, a.TranscriptPath, a.Limit, a.BeforeOffset)
	if errors.Is(err, history.ErrChatNotFound) {
		return errorf("not_found", "transcript not found")
	}
	if err != nil {
		return errorf("internal_error", "%v", err)
	}
	if page.Messages == nil {
		page.Messages = []history.ChatMessage{}
	}
	return c.reply(id, map[string]any{
		"beforeOffset": page.BeforeOffset, "hasMore": page.HasMore, "messages": page.Messages,
	})
}

func (c *conn) subscribeNativeChat(id string, p json.RawMessage) error {
	var a chatSub
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	sub := a.SubscriptionID
	if sub == "" {
		sub = a.Agent + ":" + a.SessionID
	}
	key := "chat:" + sub
	ctx, gen := c.startKeyedStream(key)
	go c.chatStream(ctx, key, gen, id, a)
	return nil
}

func (c *conn) unsubscribeNativeChat(id string, p json.RawMessage) error {
	var a struct {
		SubscriptionID string `json:"subscriptionId"`
	}
	json.Unmarshal(p, &a)
	if a.SubscriptionID == "" {
		c.stopStreamsPrefix("chat:")
	} else {
		c.stopStream("chat:" + a.SubscriptionID)
	}
	return c.reply(id, map[string]any{"unsubscribed": true})
}

// chatStream 不订阅终端画面，所以不会按手机尺寸改桌面 PTY。
func (c *conn) chatStream(ctx contextDone, key string, gen uint64, reqID string, a chatSub) {
	defer func() {
		c.clearChatWatch(key, gen)
		c.stream(reqID, map[string]any{"type": "end"})
		c.endStreamGen(key, gen)
	}()
	c.noteChat(key, gen, reqID, a)
	path := a.TranscriptPath
	pos := int64(0)
	var inode uint64
	var cursor history.ChatCursor
	announced, ready := false, false
	delay := chatPoll
	timer := time.NewTimer(delay)
	defer timer.Stop()
	var wake <-chan struct{}
	var term host.Terminal
	// 会话页开着且在前台时才算正在看这个终端；退后台由 setBackground 释放 View，避免吞掉完成推送。
	viewKey := "chat:" + key
	defer c.unwatchView(viewKey)
	// 状态行和草稿每次终端有输出都可能变，转圈符号一秒好几帧；最多这么久看一次屏幕，
	// 跳过的那次约好稍后再看，停下来的最后一帧不会漏
	status, statusAt := "", time.Time{}
	draft := newDrafter(a.Agent)
	sendDraft := func(screen []string, cols int, working bool) bool {
		if text, changed := draft.Next(screen, cols, working); changed {
			return c.stream(reqID, draft.Frame(text)) == nil
		}
		return true
	}
	var recheck <-chan time.Time
	sendStatus := func() bool {
		wantStatus := c.hasCapability("posse.status.v1")
		wantDraft := draft != nil && c.hasCapability("posse.draft.v1")
		if term == nil {
			// 终端不在了，草稿撤掉
			return !wantDraft || sendDraft(nil, 0, false)
		}
		if !wantStatus && !wantDraft {
			return true
		}
		if wait := statusEvery - time.Since(statusAt); wait > 0 {
			if recheck == nil {
				recheck = time.After(wait)
			}
			return true
		}
		recheck = nil
		statusAt = time.Now()
		agy := wantDraft && a.Agent == "antigravity"
		var screen []string
		working := false
		if !agy {
			screen = term.Screen()
		} else if term.Agent().Status == "working" {
			tid := term.Info().ID
			// 屏幕与已缓存的会话 UUID 不会同时更新，读取前后都核对前台会话锁。
			if c.srv.host.TerminalSessionID(tid) == a.SessionID {
				screen = term.Screen()
				working = term.Agent().Status == "working" && c.srv.host.TerminalSessionID(tid) == a.SessionID
				if !working {
					screen = nil
				}
			}
		}
		next := agentStatus(screen)
		if wantStatus && next != status {
			status = next
			if c.stream(reqID, map[string]any{"type": "status", "text": next}) != nil {
				return false
			}
		}
		if wantDraft {
			cols, _ := term.Size()
			if !agy {
				working = term.Agent().Status == "working" || next != ""
			}
			return sendDraft(screen, cols, working)
		}
		return true
	}
	arm := func(wait time.Duration) {
		c.noteChat(key, gen, reqID, a)
		wake = nil
		term = c.sessionTerminal(a.Agent, a.SessionID)
		if term != nil {
			wake = term.Changed()
			c.watchView(viewKey, term.Info().ID)
		} else {
			c.unwatchView(viewKey)
		}
		timer.Reset(wait)
	}
	// 先发一帧，再进入轮询。文件还没出现时只有声明了 transcriptPending 才带 pending。
	ok, wait := c.chatTick(reqID, &a, &path, &pos, &inode, &cursor, &announced, &ready, &delay, draft.Note)
	if !ok {
		return
	}
	arm(wait)
	if !sendStatus() {
		return
	}
	for {
		if c.background.Load() {
			// 手机在后台时暂停推送增量消息与状态行，避免写满已冻结的 socket 触发写超时断链；
			// 切回前台由 foregroundSignal 立即唤醒并一次性补齐最新增量，循环重取通道防瞬时切后台击穿。
			if !c.waitForeground(ctx) {
				return
			}
			ok, wait = c.chatTick(reqID, &a, &path, &pos, &inode, &cursor, &announced, &ready, &delay, draft.Note)
			if !ok {
				return
			}
			arm(wait)
			if !sendStatus() {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-timer.C:
		case <-recheck:
			recheck = nil
			if c.background.Load() {
				continue
			}
			if !sendStatus() {
				return
			}
			continue
		}
		if c.background.Load() {
			continue
		}
		ok, wait = c.chatTick(reqID, &a, &path, &pos, &inode, &cursor, &announced, &ready, &delay, draft.Note)
		if !ok {
			return
		}
		arm(wait)
		if !sendStatus() {
			return
		}
	}
}

func (c *conn) sessionTerminal(agentName, sessionID string) host.Terminal {
	if sessionID == "" {
		return nil
	}
	return c.srv.host.SessionTerminal(agentName, sessionID)
}

// chatTick 看一眼文件。ok 为 false 表示流该停（发送失败）。wait 是这一轮之后再等多久：
// 文件还没有时从 500ms 翻倍到 5s，已经有文件就保持 500ms。读到的消息另交给 seen。
func (c *conn) chatTick(reqID string, a *chatSub, path *string, pos *int64, inode *uint64, cursor *history.ChatCursor, announced, ready *bool, delay *time.Duration, seen func([]history.ChatMessage)) (bool, time.Duration) {
	// Grok 的正文会在 chat_history 和 updates 之间换。每次按请求路径重判，换了就整页重读。
	reported := a.TranscriptPath
	if *path != "" {
		reported = *path
	}
	watch := *path
	if a.Agent == "grok" || *path == "" {
		watch = history.ChatWatchPath(a.Agent, a.SessionID, reported)
	}
	if watch != *path {
		if *ready {
			// inode 对不上才会整页替换。先清掉旧文件的 inode，换过来的文件走 replacement。
			*inode = 0
			*pos = 0
		}
		*path = watch
		*cursor = history.ChatCursor{}
	}
	if dbPath, _, ok := history.OpenCodeSource(*path); ok {
		fi, err := os.Stat(dbPath)
		if err != nil || fi.IsDir() {
			if !*announced {
				frame := map[string]any{"type": "snapshot", "messages": []any{}, "hasMore": false, "beforeOffset": 0}
				if a.Capabilities.TranscriptPending == 1 {
					frame["pending"] = true
				}
				*announced = true
				if c.stream(reqID, frame) != nil {
					return false, 0
				}
			}
			wait := *delay
			*delay *= 2
			if *delay > chatPollMax {
				*delay = chatPollMax
			}
			if *delay < chatPoll {
				*delay = chatPoll
			}
			return true, wait
		}
		*delay = chatPoll
		ino := fileInode(fi)
		if !*ready || ino != *inode {
			page, err := history.ReadChatTail(a.Agent, a.SessionID, *path, a.Limit, 0)
			if err != nil {
				if errors.Is(err, history.ErrChatNotFound) {
					if !*announced {
						frame := map[string]any{"type": "snapshot", "messages": []any{}, "hasMore": false, "beforeOffset": 0}
						if a.Capabilities.TranscriptPending == 1 {
							frame["pending"] = true
						}
						*announced = true
						if c.stream(reqID, frame) != nil {
							return false, 0
						}
					}
					return true, chatPoll
				}
				ok := c.stream(reqID, map[string]any{"type": "error", "message": errtext.TextIn(c.language(), err)}) == nil
				return ok, chatPoll
			}
			if page.Messages == nil {
				page.Messages = []history.ChatMessage{}
			}
			seen(page.Messages)
			typ := "snapshot"
			if *ready {
				typ = "replacement"
			}
			if c.stream(reqID, map[string]any{
				"type": typ, "messages": page.Messages, "hasMore": page.HasMore, "beforeOffset": page.BeforeOffset,
			}) != nil {
				return false, 0
			}
			*ready = true
			*announced = true
			*inode = ino
			cursor.SeedOpenCode(*path, page.Messages)
			if n := len(page.Messages); n > 0 {
				*pos = page.Messages[n-1].Offset + 1
			} else {
				*pos = 0
			}
			return true, chatPoll
		}
		msgs, next, err := cursor.ReadNew(a.Agent, *path, *pos)
		if err != nil {
			ok := c.stream(reqID, map[string]any{"type": "error", "message": errtext.TextIn(c.language(), err)}) == nil
			return ok, chatPoll
		}
		*pos = next
		if len(msgs) == 0 {
			return true, chatPoll
		}
		seen(msgs)
		return c.stream(reqID, map[string]any{"type": "appended", "messages": msgs}) == nil, chatPoll
	}
	fi, err := os.Stat(*path)
	if err != nil || fi.IsDir() {
		if !*announced {
			frame := map[string]any{"type": "snapshot", "messages": []any{}, "hasMore": false, "beforeOffset": 0}
			if a.Capabilities.TranscriptPending == 1 {
				frame["pending"] = true
			}
			*announced = true
			if c.stream(reqID, frame) != nil {
				return false, 0
			}
		}
		wait := *delay
		*delay *= 2
		if *delay > chatPollMax {
			*delay = chatPollMax
		}
		if *delay < chatPoll {
			*delay = chatPoll
		}
		return true, wait
	}
	*delay = chatPoll
	ino := fileInode(fi)
	// announced 只表示发过“文件还没有”的空快照。第一次真正读到文件仍是 snapshot，
	// 之后变短或换了 inode（截短、压缩重写）才是 replacement。
	if !*ready || ino != *inode || fi.Size() < *pos {
		page, err := history.ReadChatTail(a.Agent, a.SessionID, *path, a.Limit, 0)
		if err != nil {
			ok := c.stream(reqID, map[string]any{"type": "error", "message": errtext.TextIn(c.language(), err)}) == nil
			return ok, chatPoll
		}
		if page.Messages == nil {
			page.Messages = []history.ChatMessage{}
		}
		seen(page.Messages)
		typ := "snapshot"
		if *ready {
			typ = "replacement"
		}
		if c.stream(reqID, map[string]any{
			"type": typ, "messages": page.Messages, "hasMore": page.HasMore, "beforeOffset": page.BeforeOffset,
		}) != nil {
			return false, 0
		}
		*ready = true
		*announced = true
		*inode = ino
		// 停在最后一个完整行之后。读的过程中新写的字节留给下一轮 appended，不把 pos 推过它们。
		*pos = completeOffset(*path, fi.Size())
		return true, chatPoll
	}
	if fi.Size() == *pos {
		return true, chatPoll
	}
	msgs, next, err := cursor.ReadNew(a.Agent, *path, *pos)
	if err != nil {
		ok := c.stream(reqID, map[string]any{"type": "error", "message": errtext.TextIn(c.language(), err)}) == nil
		return ok, chatPoll
	}
	*pos = next
	if len(msgs) == 0 {
		return true, chatPoll
	}
	seen(msgs)
	return c.stream(reqID, map[string]any{"type": "appended", "messages": msgs}) == nil, chatPoll
}

// completeOffset 把位置退到最后一个换行之后。文件末尾的半行下一轮整行再读，客户端按 id 替换。
func completeOffset(path string, size int64) int64 {
	if size <= 0 {
		return 0
	}
	f, err := os.Open(path)
	if err != nil {
		return size
	}
	defer f.Close()
	var last [1]byte
	if _, err := f.ReadAt(last[:], size-1); err != nil || last[0] == '\n' {
		return size
	}
	const chunkSize int64 = 64 << 10
	buf := make([]byte, min(size, chunkSize))
	for end := size; end > 0; {
		n := min(end, int64(len(buf)))
		start := end - n
		if _, err := f.ReadAt(buf[:n], start); err != nil {
			return size
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return start + int64(i) + 1
		}
		end = start
	}
	return 0
}

func fileInode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}

// sessionContext 是会话最后一次请求占用的上下文（Posse 扩展，声明了 posse.context.v1 才有）：
// 手机终端太窄，Claude 自己状态栏里的百分比常被截掉，手机把它写在标题下面。
// 只有 claude 和 codex 的会话文件记了用量，别家和还没有回复的会话回 known=false。
func (c *conn) sessionContext(id string, p json.RawMessage) error {
	if !c.hasCapability("posse.context.v1") {
		return errorf("method_not_found", "Unknown method: session.context")
	}
	var a chatSub
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	path := history.TranscriptPath(a.Agent, a.SessionID, a.TranscriptPath)
	ctx, ok := history.ReadReportedContext(c.srv.home, a.Agent, a.SessionID, path)
	if !ok {
		ctx, ok = history.ReadContext(a.Agent, path, "")
	}
	if !ok || ctx.ReportedPercent == nil && ctx.Window <= 0 && ctx.Used <= 0 {
		return c.reply(id, map[string]any{"known": false})
	}
	var percent *int
	if ctx.ReportedPercent != nil || ctx.Window > 0 {
		v := ctx.Percent()
		percent = &v
	}
	return c.reply(id, map[string]any{"known": true, "used": ctx.Used, "window": ctx.Window, "percent": percent})
}
