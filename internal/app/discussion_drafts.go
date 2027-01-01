package app

import (
	"fmt"
	"slices"
	"time"
)

// discRecalledAttachment 保存从预发送队列召回的附件引用，支持在输入卡预览大图、单删，并以租约免重传重新提交。
type discRecalledAttachment struct {
	Token        string
	AttachmentID string
	Name         string
	Path         string
	Type         string
	Size         int64
}

type discDraftContent struct {
	text         string
	quote        string // 引用的消息 ID
	atts         []string
	recalledAtts []discRecalledAttachment
	answerQ      string // 正在回答的问题（任务消息 ID）
	syncToLark   bool   // 飞书群会话中是否同步发往飞书群（默认 false，仅本机追问）
}

func (d discDraftContent) equal(other discDraftContent) bool {
	return d.text == other.text && d.quote == other.quote &&
		d.answerQ == other.answerQ && d.syncToLark == other.syncToLark &&
		slices.Equal(d.atts, other.atts) && slices.Equal(d.recalledAtts, other.recalledAtts)
}

type multiAnswerDraft struct {
	selected []bool
	note     string
}

type discDraft struct {
	discDraftContent
	multiAnswers map[string]multiAnswerDraft // 多选问题的未提交勾选与附言（按任务问题 ID 索引）
	clientID     string                      // 同一份内容失败后重试沿用；编辑后换 ID，避免被去重成旧消息。
	sending      bool
	request      *discDraftRequest
}

func (d *discDraft) multiDraft(question string, n int) multiAnswerDraft {
	var cur multiAnswerDraft
	if d.multiAnswers != nil {
		cur = d.multiAnswers[question]
	}
	sel := make([]bool, n)
	copy(sel, cur.selected)
	return multiAnswerDraft{selected: sel, note: cur.note}
}

func (d *discDraft) setMultiDraft(question string, cur multiAnswerDraft) {
	if d.multiAnswers == nil {
		d.multiAnswers = make(map[string]multiAnswerDraft)
	}
	d.multiAnswers[question] = multiAnswerDraft{selected: slices.Clone(cur.selected), note: cur.note}
}

type discDraftRequest struct {
	content  discDraftContent
	clientID string
	question string
	body     string
	typed    bool
}

func (b *discBoard) saveDraft() {
	if b.sel == "" {
		return
	}
	if b.drafts == nil {
		b.drafts = make(map[string]discDraft)
	}
	b.drafts[b.sel] = b.discDraft
}

// editDraft 只在界面线程调用；后台任务按发起时的讨论定位，不能借用当前输入区。
// 分屏中非焦点房间首次召回或拖入附件时可能尚未在 drafts 建键，需懒初始化并以零值草稿写回，避免丢失召回内容。
func (b *discBoard) editDraft(key string, edit func(*discDraft)) {
	if b.sel == key {
		edit(&b.discDraft)
		return
	}
	if b.drafts == nil {
		b.drafts = make(map[string]discDraft)
	}
	d := b.drafts[key]
	edit(&d)
	b.drafts[key] = d
}

func (d *discDraft) beginSend(question, body string, typed bool) *discDraftRequest {
	old := d.request
	if d.clientID == "" || old != nil && (!d.discDraftContent.equal(old.content) ||
		old.question != question || old.body != body || old.typed != typed) {
		d.clientID = fmt.Sprintf("c_%x", time.Now().UnixNano())
	}
	content := d.discDraftContent
	content.atts = slices.Clone(content.atts)
	content.recalledAtts = slices.Clone(content.recalledAtts)
	r := &discDraftRequest{content: content, clientID: d.clientID, question: question, body: body, typed: typed}
	d.request, d.sending = r, true
	return r
}

func (b *discBoard) finishSend(key string, request *discDraftRequest, success bool) {
	b.editDraft(key, func(d *discDraft) {
		if d.request != request {
			return
		}
		d.sending = false
		if !success {
			return
		}
		d.clientID, d.request = "", nil
		// 发送中仍能编辑；只清掉没有改过的输入，附件也只清理这一份。
		if request.question == "" {
			if d.discDraftContent.equal(request.content) {
				removePasted(d.atts)
				d.text, d.quote, d.atts, d.recalledAtts = "", "", nil, nil
			}
		} else if request.typed {
			content := d.discDraftContent
			// 已回答的轮询可能先于 RPC 回复退出回答模式，不算用户改写了正文。
			if content.answerQ == "" {
				content.answerQ = request.content.answerQ
			}
			if content.equal(request.content) {
				d.text, d.answerQ = "", ""
			}
		} else if d.answerQ == request.question {
			d.answerQ = ""
		}
		if request.question != "" {
			if d.multiAnswers != nil {
				delete(d.multiAnswers, request.question)
			}
			if b.choiceNotes != nil {
				delete(b.choiceNotes, request.question)
			}
		}
	})
	if ds := b.dockStates[key]; ds != nil {
		if success {
			dr := b.discDraft
			if b.sel != key {
				dr = b.drafts[key]
			}
			if len(dr.atts) == 0 && len(dr.recalledAtts) == 0 {
				ds.pruneDiscDraftThumbs(nil)
			}
		}
		if b.sel == key && ds.textSig != nil && ds.textSig.Peek() != b.text {
			if ds.inputEl == nil || !ds.inputEl.Valid() || !ds.inputEl.Composing() {
				ds.textSig.Set(b.text)
			}
		}
		ds.bumpComp()
	}
}
