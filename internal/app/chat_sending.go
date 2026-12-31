package app

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
)

// chatSentLinger 是发送确认后若 transcript 一直未出现对应消息的等待兜底时长（测试可缩短）。
var chatSentLinger = 20 * time.Second

var chatSendSeq atomic.Int64

var (
	chatPastedTagRe  = regexp.MustCompile(`</?pasted_content[^>]*>`)
	chatPastedTextRe = regexp.MustCompile(`\[Pasted text #\d+[^\]]*\]`)
	chatImageTagRe   = regexp.MustCompile(`\[Image #\d+\]`)
)

// chatSendingItem 表示桌面 Composer 已发出、尚未在 transcript 落盘的一条乐观用户消息。
type chatSendingItem struct {
	ID          string
	Text        string   // 注入目标终端的权威文本（远端上传后同步为远端路径，供 SessionChatPending 与文本对账使用）
	Caption     string   // 用户原始正文（不含临时图片路径，供乐观气泡展示及含 image-ref 落盘消息对账）
	ImagePaths  []string // 乐观展示的本地图片路径（不含非图普通文件）
	ImageCount  int      // 发出的图片附件总数（含远端无本地预览路径的情况，用于精确图文对账）
	RequestID   string
	AfterID     string
	SentAt      time.Time
	Unconfirmed bool // 到期复核发现仍滞留在终端底部输入框未提交，保留并提示用户重试
}

// chatSendKey 规范化消息正文用于乐观项与 transcript 落地消息的等值匹配：
// 剥离 <pasted_content> 标签，规整 [Pasted text #N ...] 与 [Image #N] 编号差异并折叠连续空白。
func chatSendKey(text string) string {
	s := chatPastedTagRe.ReplaceAllString(text, "")
	s = chatPastedTextRe.ReplaceAllString(s, " [Pasted] ")
	s = chatImageTagRe.ReplaceAllString(s, " [Image] ")
	return strings.Join(strings.Fields(s), " ")
}

// chatImageCaptionKey 规范化带图消息的正文：在图文对账时剥离 [Image #N] 占位与 Posse 注入的临时粘贴路径。
func chatImageCaptionKey(text string) string {
	s := chatPastedTagRe.ReplaceAllString(text, "")
	s = chatPastedTextRe.ReplaceAllString(s, " [Pasted] ")
	s = chatImageTagRe.ReplaceAllString(s, " ")
	s = stripChatPastePaths(s)
	return strings.Join(strings.Fields(s), " ")
}

// ShownAs 返回消息在列表中应使用的稳定行键：若该真实消息由某条乐观发送转正，沿用原乐观 ID 防止气泡闪烁重播。
func (st *chatStoreState) ShownAs(id string) string {
	if st != nil && st.SentAs != nil {
		if sent, ok := st.SentAs[id]; ok && sent != "" {
			return sent
		}
	}
	return id
}

// Send 立即插入一条纯文本乐观用户消息，返回其发送 ID 供 Sent / Unsend 后续收口。
func (s *chatStore) Send(text, requestID string) string {
	return s.SendWithAttachments(text, text, requestID, nil)
}

// SendWithAttachments 立即插入一条可携带图片附件的乐观用户消息，分开保存注入正文与展示正文。
func (s *chatStore) SendWithAttachments(payload, caption, requestID string, imagePaths []string) string {
	return s.SendWithAttachmentsCount(payload, caption, requestID, imagePaths, len(imagePaths))
}

// SendWithAttachmentsCount 在本机与远端发送图片时均记录准确图片数量，确保远端无本地预览路径也能完成图文对账。
func (s *chatStore) SendWithAttachmentsCount(payload, caption, requestID string, imagePaths []string, imageCount int) string {
	id := "sending:" + strconv.FormatInt(chatSendSeq.Add(1), 10)
	imgs := slices.Clone(imagePaths)
	if imageCount < len(imgs) {
		imageCount = len(imgs)
	}
	s.set(func(st *chatStoreState) {
		afterID := ""
		if n := len(st.Messages); n > 0 {
			afterID = st.Messages[n-1].ID
		}
		item := chatSendingItem{
			ID:         id,
			Text:       payload,
			Caption:    strings.TrimSpace(caption),
			ImagePaths: imgs,
			ImageCount: imageCount,
			RequestID:  requestID,
			AfterID:    afterID,
			SentAt:     time.Now(),
		}
		st.Sending = append(slices.Clone(st.Sending), item)
		st.AppendCount++
	})
	return id
}

// UpdateSendPayload 在远端附件上传完成后同步更新乐观发送项的目标注入文本，
// 确保远端 transcript 对账与 SessionChatPending 滞留核验均使用真实远端路径。
func (s *chatStore) UpdateSendPayload(id, payload string) {
	if id == "" || payload == "" {
		return
	}
	s.mu.Lock()
	if s.closed || !slices.ContainsFunc(s.state.Sending, func(it chatSendingItem) bool { return it.ID == id }) {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.set(func(st *chatStoreState) {
		next := slices.Clone(st.Sending)
		for i := range next {
			if next[i].ID == id {
				next[i].Text = payload
				st.Sending = next
				return
			}
		}
	})
}

// Sent 标记消息已由常驻进程接收，启动 linger 兜底定时器：
// 若对象已关闭或该项已在流上提前核销则直接忽略；
// 到期仍未落地时先调 session.chat.pending 核对终端输入框是否滞留，滞留则标 Unconfirmed 保留供重试，否则安全撤回。
func (s *chatStore) Sent(id string) {
	linger := chatSentLinger
	if linger <= 0 {
		return
	}
	s.mu.Lock()
	if s.closed || !slices.ContainsFunc(s.state.Sending, func(it chatSendingItem) bool { return it.ID == id }) {
		s.mu.Unlock()
		return
	}
	if s.lingerTimers == nil {
		s.lingerTimers = map[string]*time.Timer{}
	}
	if prev := s.lingerTimers[id]; prev != nil {
		prev.Stop()
	}
	s.lingerTimers[id] = time.AfterFunc(linger, func() {
		s.checkLingerTimeout(id)
	})
	s.mu.Unlock()
}

func (s *chatStore) checkLingerTimeout(id string) {
	s.mu.Lock()
	delete(s.lingerTimers, id)
	if s.closed {
		s.mu.Unlock()
		return
	}
	var item chatSendingItem
	found := false
	for _, cur := range s.state.Sending {
		if cur.ID == id {
			item = cur
			found = true
			break
		}
	}
	activeBefore := chatStoreMetaActive(s.state.Meta)
	clientFn := s.clientFn
	termID := s.termID
	baseCtx := s.closeCtx
	s.mu.Unlock()
	if !found {
		return
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	// 先核验终端底部输入框是否仍残留该已注入文本（PM-019 / PendingSubmittedInput）。
	pending := false
	if clientFn != nil {
		if c := clientFn(); c != nil {
			ctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
			ok, err := c.SessionChatPending(ctx, termID, item.Text)
			cancel()
			if err == nil && ok {
				pending = true
			}
		}
	}
	s.mu.Lock()
	closed := s.closed
	stillSending := slices.ContainsFunc(s.state.Sending, func(it chatSendingItem) bool { return it.ID == id })
	activeNow := chatStoreMetaActive(s.state.Meta)
	if !closed && stillSending && !pending && (activeBefore || activeNow) {
		// Agent 仍在 working / waiting 时，运行中追加的消息已被 CLI 收入内部队列，
		// 要等当前回合结束才会写入 transcript；此处保留乐观气泡并续约复核定时器，绝不误删。
		if linger := chatSentLinger; linger > 0 {
			if s.lingerTimers == nil {
				s.lingerTimers = map[string]*time.Timer{}
			}
			s.lingerTimers[id] = time.AfterFunc(linger, func() {
				s.checkLingerTimeout(id)
			})
		}
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if closed || !stillSending {
		return
	}
	if pending {
		s.set(func(st *chatStoreState) {
			next := slices.Clone(st.Sending)
			for i := range next {
				if next[i].ID == id {
					next[i].Unconfirmed = true
					st.Sending = next
					return
				}
			}
		})
		return
	}
	s.Unsend(id)
}

func chatStoreMetaActive(meta *rpc.SessionChatMeta) bool {
	if meta == nil {
		return false
	}
	return meta.Status == agent.StatusWorking || meta.Status == agent.StatusWaiting
}

// Unsend 立即移除尚未落地的乐观发送项（如发送 RPC 失败或超时确认已不在输入框）。
func (s *chatStore) Unsend(id string) {
	s.mu.Lock()
	if t := s.lingerTimers[id]; t != nil {
		t.Stop()
		delete(s.lingerTimers, id)
	}
	has := slices.ContainsFunc(s.state.Sending, func(it chatSendingItem) bool { return it.ID == id })
	s.mu.Unlock()
	if !has {
		return
	}
	s.set(func(st *chatStoreState) {
		st.Sending = slices.DeleteFunc(slices.Clone(st.Sending), func(it chatSendingItem) bool { return it.ID == id })
	})
}

func (s *chatStore) stopAllLingerTimersLocked() {
	for id, t := range s.lingerTimers {
		if t != nil {
			t.Stop()
		}
		delete(s.lingerTimers, id)
	}
}

func (s *chatStore) clearSendingLocked(st *chatStoreState) {
	s.stopAllLingerTimersLocked()
	st.Sending = nil
	st.SentAs = nil
}

type chatUserArrival struct {
	id       string
	text     string
	imgCount int
}

func chatMessageImageCount(m history.ChatMessage) int {
	n := 0
	for _, b := range m.Blocks {
		if b.Type == "image-ref" {
			n++
		}
	}
	return n
}

func chatSendingMatchesArrival(it chatSendingItem, arrText string, arrImgCount int) bool {
	key := chatSendKey(arrText)
	if key != "" && chatSendKey(it.Text) == key {
		return true
	}
	// 带图片附件的消息落盘后常把图片拆成 image-ref 块而正文带 [Image #N] 或仅剩 caption；
	// 纯图消息正文为空，必须同时校验图片张数一致，防止不同张数或无关来源的纯图互相核销。
	wantImgs := max(len(it.ImagePaths), it.ImageCount)
	if wantImgs > 0 && arrImgCount > 0 {
		wantCap := chatImageCaptionKey(it.Caption)
		arrCap := chatImageCaptionKey(arrText)
		if wantCap == arrCap && (wantCap != "" || arrImgCount == wantImgs) {
			return true
		}
	}
	return false
}

// chatSendingMatchesMergedArrival 处理运行中排队发出多条消息、被 CLI（如 Antigravity）合并落盘为单条 USER_INPUT 的对账：
// 绝不吞并 Unconfirmed 重试项，并要求按词边界完整包含该条待确认消息。
func chatSendingMatchesMergedArrival(it chatSendingItem, arrText string, arrImgCount int) bool {
	if it.Unconfirmed {
		return false
	}
	arrKey := chatSendKey(arrText)
	if arrKey == "" {
		return false
	}
	if itemKey := chatSendKey(it.Text); itemKey != "" && len(arrKey) > len(itemKey) {
		if strings.Contains(" "+arrKey+" ", " "+itemKey+" ") {
			return true
		}
	}
	if (len(it.ImagePaths) > 0 || it.ImageCount > 0) && arrImgCount > 0 {
		arrCapKey := chatImageCaptionKey(arrText)
		if capKey := chatImageCaptionKey(it.Caption); capKey != "" && len(arrCapKey) > len(capKey) {
			if strings.Contains(" "+arrCapKey+" ", " "+capKey+" ") {
				return true
			}
		}
	}
	return false
}

func (s *chatStore) collectNewUserArrivalsLocked(fresh []history.ChatMessage) []chatUserArrival {
	var out []chatUserArrival
	for _, m := range fresh {
		if _, exists := s.index[m.ID]; exists || m.Role != "user" {
			continue
		}
		text := chatMessagePlainText(m)
		imgs := chatMessageImageCount(m)
		if text != "" || imgs > 0 {
			out = append(out, chatUserArrival{id: m.ID, text: text, imgCount: imgs})
		}
	}
	return out
}

func (s *chatStore) reconcileArrivalsLocked(st *chatStoreState, arrivals []chatUserArrival) int {
	if len(arrivals) == 0 || len(st.Sending) == 0 {
		return 0
	}
	sending := slices.Clone(st.Sending)
	sentAs := maps.Clone(st.SentAs)
	if sentAs == nil {
		sentAs = map[string]string{}
	}
	matched := 0
	for _, arr := range arrivals {
		if len(sending) == 0 {
			break
		}
		// 仅做精确正文或图文对账匹配，绝不对无关来源消息（如手机/飞书/终端 A 面）盲目核销队首或 Unconfirmed 告警项。
		idx := slices.IndexFunc(sending, func(it chatSendingItem) bool {
			return chatSendingMatchesArrival(it, arr.text, arr.imgCount)
		})
		if idx >= 0 {
			sentID := sending[idx].ID
			sentAs[arr.id] = sentID
			if t := s.lingerTimers[sentID]; t != nil {
				t.Stop()
				delete(s.lingerTimers, sentID)
			}
			sending = slices.Delete(sending, idx, idx+1)
			matched++
			continue
		}
		// 运行中连续排队发出的多条消息可能被 CLI 合并成单条 USER_INPUT 落盘，逐条按完整边界核销。
		var kept []chatSendingItem
		for _, it := range sending {
			if chatSendingMatchesMergedArrival(it, arr.text, arr.imgCount) {
				if _, has := sentAs[arr.id]; !has {
					sentAs[arr.id] = it.ID
				}
				if t := s.lingerTimers[it.ID]; t != nil {
					t.Stop()
					delete(s.lingerTimers, it.ID)
				}
				matched++
				continue
			}
			kept = append(kept, it)
		}
		sending = kept
	}
	if matched > 0 {
		st.Sending = sending
		st.SentAs = sentAs
	}
	return matched
}

func (s *chatStore) reconcilePageLocked(st *chatStoreState) {
	// 只保留当前页面中仍存在的 SentAs 映射。
	var kept map[string]string
	for _, m := range st.Messages {
		if sent, ok := st.SentAs[m.ID]; ok {
			if kept == nil {
				kept = map[string]string{}
			}
			kept[m.ID] = sent
		}
	}
	st.SentAs = kept
	if len(st.Sending) == 0 {
		return
	}
	sentAs := maps.Clone(st.SentAs)
	if sentAs == nil {
		sentAs = map[string]string{}
	}
	sending := slices.DeleteFunc(slices.Clone(st.Sending), func(it chatSendingItem) bool {
		from := 0
		needRecentTimestamp := false
		if it.AfterID != "" {
			if pos, ok := s.index[it.AfterID]; ok {
				from = pos + 1
			} else {
				// AfterID 不在当前页内时，禁止回扫早于发出时刻的旧历史消息。
				needRecentTimestamp = true
			}
		}
		cutoff := it.SentAt.Add(-2 * time.Second)
		for i := from; i < len(st.Messages); i++ {
			m := st.Messages[i]
			if m.Role != "user" {
				continue
			}
			if needRecentTimestamp {
				if m.Timestamp == nil || *m.Timestamp == 0 || time.UnixMilli(*m.Timestamp).Before(cutoff) {
					continue
				}
			}
			plain := chatMessagePlainText(m)
			imgs := chatMessageImageCount(m)
			_, used := sentAs[m.ID]
			if (!used && chatSendingMatchesArrival(it, plain, imgs)) || chatSendingMatchesMergedArrival(it, plain, imgs) {
				if !used {
					sentAs[m.ID] = it.ID
				}
				if t := s.lingerTimers[it.ID]; t != nil {
					t.Stop()
					delete(s.lingerTimers, it.ID)
				}
				return true
			}
		}
		return false
	})
	st.Sending = sending
	if len(sentAs) > 0 {
		st.SentAs = sentAs
	}
}

func chatMessagePlainText(m history.ChatMessage) string {
	var parts []string
	for _, b := range m.Blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	return strings.Join(parts, "\n")
}
