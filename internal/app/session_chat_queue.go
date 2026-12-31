package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/media"
	"posse/internal/rpc"
)

const (
	chatQueueMaxVisibleThumbs = 3
	chatQueueTrayMaxH         = 180
	chatLightboxMaxPixels     = 1600 * 1200
)

type chatLightboxSource uint8

const (
	chatLightboxNone chatLightboxSource = iota
	chatLightboxQueue
	chatLightboxDraft
)

type chatLightboxEntry struct {
	AttIndex   int // 在所属消息附件列表中的原始下标（供单项移出精确删除）
	Path       string
	Name       string
	OwnedLocal bool
	OnTarget   bool
	Thumb      *ui.Bitmap
}

type chatLightboxState struct {
	open       bool
	openSig    *ui.Signal[bool]
	revSig     *ui.Signal[uint64]
	source     chatLightboxSource
	itemID     string
	queuePos   int
	index      int
	loadingKey string
	fullPath   string
	fullBitmap *ui.Bitmap
	fullInfo   imageInfo
	fullErr    string
	mediaDoc   *fileDoc
}

func (st *chatLightboxState) syncMediaDoc(path string, bm *ui.Bitmap, info imageInfo) *fileDoc {
	if bm == nil {
		st.mediaDoc = nil
		return nil
	}
	if info.w <= 0 || info.h <= 0 {
		bw, bh := bm.Size()
		info.w, info.h = bw, bh
	}
	if st.mediaDoc != nil && st.mediaDoc.img == bm && st.mediaDoc.path == path {
		st.mediaDoc.imgInfo = info
		return st.mediaDoc
	}
	st.mediaDoc = &fileDoc{fileDocument: &fileDocument{
		path:    path,
		kind:    docImage,
		img:     bm,
		imgInfo: info,
	}}
	return st.mediaDoc
}

func (cv *sessionCardView) bumpQueue() {
	if cv != nil && cv.queueRevSig != nil {
		cv.queueRevSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (cv *sessionCardView) initLightbox() {
	if cv == nil {
		return
	}
	if cv.lightbox.openSig == nil {
		cv.lightbox.openSig = ui.NewSignal(false)
	}
	if cv.lightbox.revSig == nil {
		cv.lightbox.revSig = ui.NewSignal(uint64(1))
	}
}

func (cv *sessionCardView) bumpLightbox() {
	if cv != nil && cv.lightbox.revSig != nil {
		cv.lightbox.revSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (cv *sessionCardView) closeLightbox() {
	if cv == nil {
		return
	}
	cv.lightbox.open = false
	cv.lightbox.source = chatLightboxNone
	cv.lightbox.itemID = ""
	cv.lightbox.queuePos = 0
	cv.lightbox.index = 0
	cv.lightbox.loadingKey = ""
	cv.lightbox.fullPath = ""
	cv.lightbox.fullBitmap = nil
	cv.lightbox.fullInfo = imageInfo{}
	cv.lightbox.fullErr = ""
	cv.lightbox.mediaDoc = nil
	if cv.lightbox.openSig != nil {
		cv.lightbox.openSig.Set(false)
	}
	cv.bumpLightbox()
}

func (cv *sessionCardView) setQueueBusy(key string, busy bool) {
	if cv == nil {
		return
	}
	if busy {
		if cv.queueBusy == nil {
			cv.queueBusy = map[string]bool{}
		}
		cv.queueBusy[key] = true
	} else {
		delete(cv.queueBusy, key)
	}
	cv.bumpQueue()
}

func (cv *sessionCardView) isQueueBusy(key string) bool {
	return cv != nil && (cv.queueBusy[key] || cv.queueBusy["*"])
}

func (a *app) focusChatSnippetTarget(ws *workspace, termID string, cv *sessionCardView, col int) {
	if ws != nil && a.splitShown() && col >= 0 && col != a.pane {
		a.focusColumn(ws, col, false)
	}
	if cv != nil && cv.comp.inputEl != nil && cv.comp.inputEl.Valid() {
		cv.comp.inputEl.Focus()
		return
	}
	a.focusTerm = true
}

// setChatComposerTextAtEnd 同步更新输入框正文并把光标移到文本末尾，避免仅改 textSig 时光标留在开头。
func setChatComposerTextAtEnd(cv *sessionCardView, next string) {
	if cv == nil {
		return
	}
	cv.comp.text = next
	if in := cv.comp.inputEl; in != nil && in.Valid() {
		in.ReplaceText(0, math.MaxInt, next)
		end := utf8.RuneCountInString(next)
		in.SetTextSelection(end, end)
	}
	if cv.comp.textSig != nil && cv.comp.textSig.Peek() != next {
		cv.comp.textSig.Set(next)
	}
}

// insertChatSnippet 将提示词片段填入活跃对话视图输入框并聚焦，保持留在对话视图不切回终端。
func (a *app) insertChatSnippet(ws *workspace, termID string, cv *sessionCardView, col int, text string) {
	if cv == nil || text == "" {
		return
	}
	cv.initComposer(a.state.ChatDrafts[termID])
	curText := cv.comp.text
	if cv.comp.textSig != nil {
		curText = cv.comp.textSig.Peek()
	}
	next := text
	if strings.TrimSpace(curText) != "" {
		next = strings.TrimRight(curText, "\n") + "\n" + text
	}
	setChatComposerTextAtEnd(cv, next)
	cv.comp.err = ""
	cv.comp.histIdx = -1
	cv.comp.histSavedDraft = ""
	cv.comp.slashSkipText = ""
	a.scheduleChatDraftSave(termID, cv)
	cv.bumpComp()
	a.focusChatSnippetTarget(ws, termID, cv, col)
}

// sendChatSnippetDirect 在对话视图内直接发送或入队提示词片段，绝不切回终端也不清空用户输入框草稿与附件。
func (a *app) sendChatSnippetDirect(ws *workspace, termID string, cv *sessionCardView, col int, text string) {
	if cv == nil || !cv.usingChatStore() {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	a.focusChatSnippetTarget(ws, termID, cv, col)
	st := cv.store.State()
	ag := st.Agent
	expectedSID := st.SessionID
	var term *terminalInfo
	if _, t := a.findTerminal(termID); t != nil {
		term = t
		if ag == "" {
			ag = t.Agent
		}
		if expectedSID == "" {
			expectedSID = sessionID(*t)
		}
	}
	bracketed := st.Meta == nil || st.Meta.Bracketed
	sendText := strings.TrimSpace(text)
	if !bracketed && strings.Contains(sendText, "\n") {
		sendText = flattenTerminalLine(sendText)
	}
	if sendText == "" {
		return
	}
	cv.recordChatHistory(sendText)
	reqID := fmt.Sprintf("chatsn-%d-%d", time.Now().UnixNano(), chatSendSeq.Add(1))
	store := cv.store

	if a.chatShouldQueueSubmit(termID, cv) {
		go func() {
			ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
			defer cancel()
			res, err := r.client.SessionChatQueueEnqueue(ctx, rpc.SessionChatQueueEnqueueParams{
				Terminal:          termID,
				Text:              sendText,
				Caption:           sendText,
				RawText:           sendText,
				ExpectedSessionID: expectedSID,
				RequestID:         reqID,
			})
			if err != nil {
				a.updateScoped(nil, func() {
					if !r.current() || a.cardViews[termID] != cv {
						return
					}
					cv.comp.err = errtext.Text(err)
					cv.bumpComp()
				})
				return
			}
			store.ApplyQueue(res.Queue)
		}()
		return
	}

	if term != nil && term.AgentState != nil && term.AgentState.Status == agent.StatusWaiting {
		cv.comp.err = appL().CheatsheetAgentWaiting(agentTitle(ag))
		cv.bumpComp()
		return
	}

	sendID := ""
	if !agent.IsSlashCommand(ag, sendText) {
		sendID = store.SendWithAttachments(sendText, sendText, reqID, nil)
		if cv.listEl != nil && cv.listEl.Valid() {
			cv.listEl.ScrollToEnd()
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
		defer cancel()
		_, err := r.client.SessionChatSend(ctx, rpc.SessionChatSendParams{
			Terminal:          termID,
			Text:              sendText,
			Enter:             true,
			ExpectedSessionID: expectedSID,
			RequestID:         reqID,
		})
		if err != nil {
			if sendID != "" {
				store.Unsend(sendID)
			}
			a.updateScoped(nil, func() {
				if !r.current() || a.cardViews[termID] != cv {
					return
				}
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
			})
			return
		}
		if sendID != "" {
			store.Sent(sendID)
		}
	}()
}

// resetQueueUIState 在切走标签、翻回终端或切换会话时释放排队缩略图纹理并清理瞬时忙态。
func (cv *sessionCardView) resetQueueUIState(resetCollapse bool) {
	if cv == nil {
		return
	}
	cv.queueThumbs = nil
	cv.queueThumbPending = nil
	cv.queueBusy = nil
	if resetCollapse {
		cv.queueCollapsed = false
	}
	cv.bumpQueue()
}

// pruneQueueThumbs 清理已离开当前队列的缩略图纹理，避免长时间排队出队后缓存单向增长。
func (cv *sessionCardView) pruneQueueThumbs(items []rpc.SessionChatQueueItem) {
	if cv == nil || len(cv.queueThumbs) == 0 {
		return
	}
	keep := make(map[string]struct{}, len(items)*2)
	for _, it := range items {
		for _, att := range it.Attachments {
			if att.IsImage && att.Path != "" {
				keep[att.Path] = struct{}{}
			}
		}
	}
	for path := range cv.queueThumbs {
		if _, ok := keep[path]; !ok {
			delete(cv.queueThumbs, path)
		}
	}
}

// --- 排队消息写操作（由常驻进程托管，切标签或关窗后依然存活）

func (a *app) enqueueChatComposer(termID string, cv *sessionCardView) {
	if cv == nil || !cv.usingChatStore() || cv.comp.sending {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	rawText := cv.comp.text
	if cv.comp.textSig != nil {
		rawText = cv.comp.textSig.Peek()
	}
	atts := slices.Clone(cv.comp.atts)
	cites := slices.Clone(cv.comp.cites)
	if strings.TrimSpace(rawText) == "" && len(atts) == 0 && len(cites) == 0 {
		return
	}
	sendText := formatChatQuotedText(cites, rawText)

	st := cv.store.State()
	expectedSID := st.SessionID
	if expectedSID == "" {
		if _, term := a.findTerminal(termID); term != nil {
			expectedSID = sessionID(*term)
		}
	}
	bracketed := st.Meta == nil || st.Meta.Bracketed
	localPaths := make([]string, 0, len(atts))
	for _, att := range atts {
		localPaths = append(localPaths, att.Path)
	}
	previewPayload := buildChatPayload(sendText, atts, localPaths, bracketed)
	if !bracketed && strings.Contains(previewPayload, "\n") {
		cv.comp.err = appL().ChatComposerMultilineNoBracket()
		cv.bumpComp()
		return
	}

	// 清空输入框，先记住已解码缩略图供托盘瞬显（尤其是远端粘贴图免二次拉取）。
	cv.recordChatHistory(rawText)
	cv.comp.sending = true
	cv.comp.err = ""
	cv.comp.text = ""
	cv.comp.atts = nil
	cv.comp.cites = nil
	cv.comp.slashSkipText = ""
	if cv.comp.textSig != nil {
		cv.comp.textSig.Set("")
	}
	cv.cancelComposerTimers()
	a.saveChatDraftNow(termID, "")
	cv.bumpComp()
	if in := cv.comp.inputEl; in != nil && in.Valid() {
		in.Focus()
	}

	reqID := fmt.Sprintf("chatq-%d-%d", time.Now().UnixNano(), chatSendSeq.Add(1))
	store := cv.store

	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
		defer cancel()

		qAtts := make([]rpc.SessionChatQueueAttachment, 0, len(atts))
		finalPaths := make([]string, 0, len(atts))
		seededThumbs := map[string]*ui.Bitmap{}
		for _, att := range atts {
			finalPath := att.Path
			onTarget := att.OnTarget
			if r.client.Remote && !onTarget {
				rp, err := r.client.PasteFile(ctx, att.Path)
				if err != nil {
					a.finishChatSendError(r, termID, cv, store, "", rawText, atts, cites, err)
					return
				}
				finalPath = rp
				onTarget = true
			}
			finalPaths = append(finalPaths, finalPath)
			qAtts = append(qAtts, rpc.SessionChatQueueAttachment{
				Path:       finalPath,
				Name:       cmp.Or(att.Name, filepath.Base(finalPath)),
				IsImage:    att.IsImage,
				OwnedLocal: att.OwnedLocal,
				OnTarget:   onTarget,
			})
			if att.IsImage && att.Thumb != nil {
				seededThumbs[finalPath] = att.Thumb
			}
		}

		payload := buildChatPayload(sendText, atts, finalPaths, bracketed)
		res, err := r.client.SessionChatQueueEnqueue(ctx, rpc.SessionChatQueueEnqueueParams{
			Terminal:          termID,
			Text:              payload,
			Caption:           strings.TrimSpace(rawText),
			RawText:           rawText,
			Cites:             cites,
			Attachments:       qAtts,
			ExpectedSessionID: expectedSID,
			RequestID:         reqID,
		})
		if err != nil {
			var re *rpc.Error
			if errors.As(err, &re) && re.Code == rpc.CodeOutcomeUnknown {
				a.resolveUnknownChatEnqueue(r, termID, cv, store, rawText, atts, cites, seededThumbs, re)
				return
			}
			a.finishChatSendError(r, termID, cv, store, "", rawText, atts, cites, err)
			return
		}
		store.ApplyQueue(res.Queue)
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			if len(seededThumbs) > 0 {
				if cv.queueThumbs == nil {
					cv.queueThumbs = map[string]*ui.Bitmap{}
				}
				for path, bm := range seededThumbs {
					cv.queueThumbs[path] = bm
				}
			}
			cv.comp.sending = false
			cv.bumpComp()
			cv.bumpQueue()
		})
	}()
}

// resolveUnknownChatEnqueue 在排队写 RPC 断连且结果未知（outcome_unknown）时先查 desktop.operation 终态，
// 已入队成功则直接应用最新队列不恢复草稿，避免用户重发生成新 RequestID 导致重复入队。
func (a *app) resolveUnknownChatEnqueue(r appRequest, termID string, cv *sessionCardView, store *chatStore, rawText string, atts []chatAttachment, cites []string, seededThumbs map[string]*ui.Bitmap, re *rpc.Error) {
	var ref rpc.DesktopOperationRef
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &ref) == nil && rpc.ValidDesktopOperationRef(ref) && r.client != nil {
		ctx, cancel := context.WithTimeout(a.windowContext(), 5*time.Second)
		op, opErr := r.client.DesktopOperationStatus(ctx, ref)
		cancel()
		if opErr == nil && op.State == "done" {
			if op.Error == nil {
				var res rpc.SessionChatQueueResult
				if len(op.Result) > 0 && json.Unmarshal(op.Result, &res) == nil {
					store.ApplyQueue(res.Queue)
				}
				a.updateScoped(nil, func() {
					if !r.current() || a.cardViews[termID] != cv {
						return
					}
					if len(seededThumbs) > 0 {
						if cv.queueThumbs == nil {
							cv.queueThumbs = map[string]*ui.Bitmap{}
						}
						for path, bm := range seededThumbs {
							cv.queueThumbs[path] = bm
						}
					}
					cv.comp.sending = false
					cv.bumpComp()
					cv.bumpQueue()
				})
				return
			}
			a.finishChatSendError(r, termID, cv, store, "", rawText, atts, cites, op.Error)
			return
		}
	}
	a.updateScoped(nil, func() {
		if !r.current() || a.cardViews[termID] != cv {
			return
		}
		cv.comp.sending = false
		cv.comp.err = appL().ChatComposerUnknownOutcome()
		cv.bumpComp()
	})
}

func (a *app) removeChatQueueItem(termID string, cv *sessionCardView, itemID string) {
	if cv == nil || !cv.usingChatStore() || itemID == "" || cv.isQueueBusy(itemID) {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	expectedSID := cv.store.State().SessionID
	cv.setQueueBusy(itemID, true)
	store := cv.store
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		defer cancel()
		res, err := r.client.SessionChatQueueRemove(ctx, rpc.SessionChatQueueRemoveParams{
			Terminal:          termID,
			ItemID:            itemID,
			ExpectedSessionID: expectedSID,
		})
		if err == nil {
			store.ApplyQueue(res.Queue)
		}
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			cv.setQueueBusy(itemID, false)
			if err != nil {
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
			} else if cv.lightbox.open && cv.lightbox.source == chatLightboxQueue && cv.lightbox.itemID == itemID {
				cv.closeLightbox()
			}
		})
	}()
}

// recallChatQueueItem 把排队消息移回输入框编辑：先预检附件合并上限，服务端置 SkipCleanup=true 保留本机粘贴临时图；
// 若输入框里已有正在写的草稿则非破坏性合并，不丢失已有内容。
func (a *app) recallChatQueueItem(termID string, cv *sessionCardView, itemID string) {
	if cv == nil || !cv.usingChatStore() || itemID == "" || cv.isQueueBusy(itemID) {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	st := cv.store.State()
	// 发起删除前先检查合并后附件数是否超上限，超限时直接提示而不先从服务端删掉条目。
	if idx := slices.IndexFunc(st.Queue.Items, func(it rpc.SessionChatQueueItem) bool { return it.ID == itemID }); idx >= 0 {
		total := len(cv.comp.atts)
		for _, qAtt := range st.Queue.Items[idx].Attachments {
			if !slices.ContainsFunc(cv.comp.atts, func(cur chatAttachment) bool { return cur.Path == qAtt.Path }) {
				total++
			}
		}
		if total > maxChatAttachments {
			cv.comp.err = appL().DiscTooManyAttachments(maxChatAttachments)
			cv.bumpComp()
			return
		}
	}
	expectedSID := st.SessionID
	cv.setQueueBusy(itemID, true)
	store := cv.store
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		defer cancel()
		res, err := r.client.SessionChatQueueRemove(ctx, rpc.SessionChatQueueRemoveParams{
			Terminal:          termID,
			ItemID:            itemID,
			SkipCleanup:       true,
			ExpectedSessionID: expectedSID,
		})
		if err == nil {
			store.ApplyQueue(res.Queue)
		}
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				// 视图已解绑但服务端条目已移出：把召回正文合并落盘到草稿并安全回收本机临时图，防止丢字或漏文件。
				if err == nil && res.Removed != nil {
					rm := *res.Removed
					recalled := rm.RawText
					if strings.TrimSpace(recalled) == "" && len(rm.Attachments) == 0 && len(rm.Cites) == 0 {
						recalled = rm.Text
					}
					if strings.TrimSpace(recalled) != "" {
						curDraft := a.state.ChatDrafts[termID]
						merged := recalled
						if strings.TrimSpace(curDraft) != "" {
							merged = strings.TrimRight(recalled, "\n") + "\n" + curDraft
						}
						a.saveChatDraftNow(termID, merged)
					}
					if !r.client.Remote {
						for _, qAtt := range rm.Attachments {
							if qAtt.OwnedLocal && qAtt.Path != "" {
								removeSafeLocalPasteTemp(qAtt.Path)
							}
						}
					}
				}
				return
			}
			cv.setQueueBusy(itemID, false)
			if err != nil {
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
				return
			}
			if cv.lightbox.open && cv.lightbox.source == chatLightboxQueue && cv.lightbox.itemID == itemID {
				cv.closeLightbox()
			}
			if res.Removed == nil {
				return
			}
			rm := *res.Removed
			recalledText := rm.RawText
			if strings.TrimSpace(recalledText) == "" && len(rm.Attachments) == 0 && len(rm.Cites) == 0 {
				recalledText = rm.Text
			}
			curText := cv.comp.text
			if cv.comp.textSig != nil {
				curText = cv.comp.textSig.Peek()
			}
			mergedText := recalledText
			if strings.TrimSpace(curText) != "" {
				if strings.TrimSpace(recalledText) != "" {
					mergedText = strings.TrimRight(recalledText, "\n") + "\n" + curText
				} else {
					mergedText = curText
				}
			}
			setChatComposerTextAtEnd(cv, mergedText)
			a.scheduleChatDraftSave(termID, cv)

			if len(rm.Cites) > 0 {
				mergedCites := append(slices.Clone(rm.Cites), cv.comp.cites...)
				if len(mergedCites) > 3 {
					mergedCites = mergedCites[:3]
				}
				cv.comp.cites = mergedCites
			}
			if len(rm.Attachments) > 0 {
				mergedAtts := slices.Clone(cv.comp.atts)
				type thumbJob struct {
					id   string
					path string
				}
				var jobs []thumbJob
				for _, qAtt := range rm.Attachments {
					if slices.ContainsFunc(mergedAtts, func(it chatAttachment) bool { return it.Path == qAtt.Path }) {
						continue
					}
					if len(mergedAtts) >= maxChatAttachments {
						cv.comp.err = appL().DiscTooManyAttachments(maxChatAttachments)
						break
					}
					attID := fmt.Sprintf("att-%d-%d", time.Now().UnixNano(), len(mergedAtts))
					var cached *ui.Bitmap
					if cv.queueThumbs != nil {
						cached = cv.queueThumbs[qAtt.Path]
					}
					// 远端召回绝不把远端路径标记为本机 OwnedLocal，本机也必须经安全临时图边界二次校验。
					ownedLocal := !r.client.Remote && qAtt.OwnedLocal && isSafeLocalPasteTemp(qAtt.Path)
					mergedAtts = append(mergedAtts, chatAttachment{
						ID:         attID,
						Path:       qAtt.Path,
						Name:       cmp.Or(qAtt.Name, filepath.Base(qAtt.Path)),
						IsImage:    qAtt.IsImage,
						Thumb:      cached,
						OwnedLocal: ownedLocal,
						OnTarget:   qAtt.OnTarget,
					})
					if qAtt.IsImage && cached == nil && !(r.client != nil && r.client.Remote && qAtt.OnTarget) {
						jobs = append(jobs, thumbJob{id: attID, path: qAtt.Path})
					}
				}
				cv.comp.atts = mergedAtts
				for _, job := range jobs {
					j := job
					go func() {
						chatThumbSem <- struct{}{}
						bm := decodeChatAttachmentThumbFile(j.path)
						<-chatThumbSem
						if bm == nil {
							return
						}
						a.updateScoped(nil, func() {
							if !r.current() || a.cardViews[termID] != cv {
								return
							}
							for i := range cv.comp.atts {
								if cv.comp.atts[i].ID == j.id {
									cv.comp.atts[i].Thumb = bm
									cv.bumpComp()
									break
								}
							}
						})
					}()
				}
			}
			cv.comp.err = ""
			cv.bumpComp()
			if in := cv.comp.inputEl; in != nil && in.Valid() {
				in.Focus()
			}
		})
	}()
}

func (a *app) sendChatQueueItemNow(termID string, cv *sessionCardView, itemID string) {
	if cv == nil || !cv.usingChatStore() || itemID == "" || cv.isQueueBusy(itemID) {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	expectedSID := cv.store.State().SessionID
	cv.setQueueBusy(itemID, true)
	store := cv.store
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 25*time.Second)
		defer cancel()
		res, err := r.client.SessionChatQueueSendNow(ctx, rpc.SessionChatQueueSendNowParams{
			Terminal:          termID,
			ItemID:            itemID,
			ExpectedSessionID: expectedSID,
		})
		if err == nil {
			store.ApplyQueue(res.Queue)
		}
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			cv.setQueueBusy(itemID, false)
			if err != nil {
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
			} else if cv.lightbox.open && cv.lightbox.source == chatLightboxQueue && cv.lightbox.itemID == itemID {
				cv.closeLightbox()
			}
		})
	}()
}

func (a *app) resumeChatQueue(termID string, cv *sessionCardView) {
	if cv == nil || !cv.usingChatStore() || cv.isQueueBusy("resume") {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	expectedSID := cv.store.State().SessionID
	cv.setQueueBusy("resume", true)
	store := cv.store
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		defer cancel()
		res, err := r.client.SessionChatQueueResume(ctx, rpc.SessionChatQueueResumeParams{
			Terminal:          termID,
			ExpectedSessionID: expectedSID,
		})
		if err == nil {
			store.ApplyQueue(res.Queue)
		}
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			cv.setQueueBusy("resume", false)
			if err != nil {
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
			}
		})
	}()
}

func (a *app) removeChatQueueAttachment(termID string, cv *sessionCardView, itemID string, attIdx int) {
	if cv == nil || !cv.usingChatStore() || itemID == "" || attIdx < 0 || cv.isQueueBusy(itemID) {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	expectedSID := cv.store.State().SessionID
	cv.setQueueBusy(itemID, true)
	store := cv.store
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		defer cancel()
		idx := attIdx
		res, err := r.client.SessionChatQueueRemove(ctx, rpc.SessionChatQueueRemoveParams{
			Terminal:          termID,
			ItemID:            itemID,
			AttachmentIndex:   &idx,
			ExpectedSessionID: expectedSID,
		})
		if err == nil {
			store.ApplyQueue(res.Queue)
		}
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			cv.setQueueBusy(itemID, false)
			if err != nil {
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
				return
			}
			if cv.lightbox.open && cv.lightbox.source == chatLightboxQueue && cv.lightbox.itemID == itemID {
				imgs, _ := cv.resolveLightboxImages()
				if len(imgs) == 0 {
					cv.closeLightbox()
				} else {
					if cv.lightbox.index >= len(imgs) {
						cv.lightbox.index = len(imgs) - 1
					}
					cv.lightbox.fullPath = ""
					cv.lightbox.fullBitmap = nil
					cv.lightbox.fullErr = ""
					cv.bumpLightbox()
					a.ensureChatLightboxBitmap(termID, cv, imgs[cv.lightbox.index])
				}
			}
		})
	}()
}

// --- 排队缩略图异步缓存

func (a *app) ensureChatQueueThumb(termID string, cv *sessionCardView, att rpc.SessionChatQueueAttachment) *ui.Bitmap {
	if cv == nil || !att.IsImage || att.Path == "" {
		return nil
	}
	if cv.queueThumbs != nil {
		if bm, ok := cv.queueThumbs[att.Path]; ok {
			return bm
		}
	}
	if cv.queueThumbPending != nil && cv.queueThumbPending[att.Path] {
		return nil
	}
	r := a.request()
	if !r.current() {
		return nil
	}
	if cv.queueThumbPending == nil {
		cv.queueThumbPending = map[string]bool{}
	}
	cv.queueThumbPending[att.Path] = true
	path := att.Path
	onTarget := att.OnTarget
	var wsRoot string
	if w, _ := a.findTerminal(termID); w != nil {
		wsRoot = w.Path
	}
	go func() {
		chatThumbSem <- struct{}{}
		var bm *ui.Bitmap
		if r.client != nil && r.client.Remote && onTarget {
			if wsRoot != "" {
				if rel, err := filepath.Rel(wsRoot, path); err == nil && filepath.IsLocal(rel) {
					ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
					data, _, readErr := r.client.ReadResource(ctx, wsRoot, filepath.ToSlash(rel), files.MaxSize)
					cancel()
					if readErr == nil {
						bm = decodeChatAttachmentThumbBytes(data)
					}
				}
			}
		} else {
			bm = decodeChatAttachmentThumbFile(path)
		}
		<-chatThumbSem
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			delete(cv.queueThumbPending, path)
			if bm == nil {
				return
			}
			if cv.queueThumbs == nil {
				cv.queueThumbs = map[string]*ui.Bitmap{}
			}
			cv.queueThumbs[path] = bm
			cv.bumpQueue()
			if cv.lightbox.open && cv.lightbox.source == chatLightboxQueue {
				cv.bumpLightbox()
			}
		})
	}()
	return nil
}

// --- 排队消息折叠托盘（紧贴输入框上方，无悬停弹层，缩略图点击直开共享大图预览）

func chatQueueFingerprint(q rpc.SessionChatQueueState, busy map[string]bool) uint64 {
	h := fnv.New64a()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	if q.Paused {
		write("P")
	}
	write(q.PauseReason)
	write(q.PauseError)
	for _, it := range q.Items {
		write(it.ID)
		write(it.Caption)
		write(it.RawText)
		if busy[it.ID] {
			write("B")
		}
		for _, att := range it.Attachments {
			write(att.Path)
			if att.IsImage {
				write("I")
			}
		}
	}
	if busy["resume"] {
		write("R")
	}
	return h.Sum64()
}

func (a *app) chatQueueTray(c *ui.Context, termID string, cv *sessionCardView) {
	type queueTrayKey struct {
		show      bool
		count     int
		paused    bool
		collapsed bool
		waiting   bool
		canWrite  bool
		sig       uint64
		rev       uint64
		theme     *ui.Theme
		locale    string
	}
	ui.DynamicOn(func() queueTrayKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		var rev uint64
		if cv.queueRevSig != nil {
			rev = cv.queueRevSig.Get()
		}
		k := queueTrayKey{
			collapsed: cv.queueCollapsed,
			waiting:   a.chatTerminalWaiting(termID) || cv.chatHasPendingPermissions(),
			canWrite:  a.request().canWrite(),
			rev:       rev,
			theme:     currentTheme(c),
			locale:    c.Locale(),
		}
		if !cv.usingChatStore() {
			return k
		}
		q := cv.store.State().Queue
		if len(q.Items) == 0 {
			return k
		}
		k.show = true
		k.count = len(q.Items)
		k.paused = q.Paused
		k.sig = chatQueueFingerprint(q, cv.queueBusy)
		return k
	}, func(k queueTrayKey) {
		if !k.show {
			cv.pruneQueueThumbs(nil)
			return
		}
		q := cv.store.State().Queue
		cv.pruneQueueThumbs(q.Items)
		if len(q.Items) == 0 {
			return
		}
		t, p := curPalette()
		m := L()
		cardBg := p.wash
		if t != nil && t.Dark {
			cardBg = p.raised
		}

		a.transcriptColumn(func() {
			tray := ui.Column().Key("chat-queue-tray").Style(
				style.Width(style.Fill),
				style.Radius(rCard),
				style.Background(cardBg),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Overflow(style.Clip),
				style.NoShrink(true),
			)
			tray.Children(func() {
				// 顶部折叠栏：左侧折叠/标题/计数/状态说明，右侧可选「继续发送」按钮
				ui.Row().Key("chat-queue-header").Style(
					style.Width(style.Fill),
					style.Padding(6, 10),
					style.Gap(8),
					style.Align(style.Center),
				).Children(func() {
					toggle := ui.Row().Key("chat-queue-toggle").Style(
						style.Grow(1),
						style.Shrink(1),
						style.MinWidth(0),
						style.Gap(6),
						style.Align(style.Center),
					).Role(ui.RoleButton).Label(m.ChatQueueToggleCollapse())
					toggle.Children(func() {
						chev := iconDown
						if k.collapsed {
							chev = iconChevron
						}
						styledIcon(chev, fsSmall, p.faint)
						smallText(m.ChatQueueTitle(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
						ui.Row().Style(
							style.Padding(0, 6),
							style.Height(sz(18)),
							style.Radius(full(sz(18))),
							style.Background(p.fill),
							style.Align(style.Center),
							style.Justify(style.Center),
							style.NoShrink(true),
						).Children(func() {
							ui.Text(strconv.Itoa(len(q.Items))).Style(
								style.FontSize(fsSmall),
								style.FontWeight(style.Weight(fwMedium)),
								style.TextColor(style.Palette.TextMuted),
								style.FontFeatures("tnum"),
								style.SingleLine(true),
							)
						})

						sub := m.ChatQueueSubtitleWorking()
						subCol := p.faint
						switch {
						case q.Paused && q.PauseReason == "send_failed":
							sub = m.ChatQueueSubtitleFailed()
							if detail := oneLine(q.PauseError); detail != "" {
								sub += " · " + detail
							}
							subCol = style.Palette.Danger
						case q.Paused:
							sub = m.ChatQueueSubtitlePaused()
							subCol = p.honey
						case k.waiting:
							sub = m.ChatQueueSubtitleWaiting()
						}
						smallText(sub, subCol, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					})
					pressable(toggle).OnClick(func() {
						cv.queueCollapsed = !cv.queueCollapsed
						cv.bumpQueue()
					})

					if q.Paused {
						resumeBusy := cv.isQueueBusy("resume")
						resumeBtn := ui.Row().Key("chat-queue-resume").Style(
							style.Height(sz(22)),
							style.Padding(0, 8),
							style.Radius(full(sz(22))),
							style.Background(style.Palette.Accent.Alpha(0.14)),
							style.Hover(style.Background(style.Palette.Accent.Alpha(0.22))),
							style.Align(style.Center),
							style.Justify(style.Center),
							style.NoShrink(true),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(m.ChatQueueResume()).Disabled(!k.canWrite || resumeBusy).KeepFocus()
						resumeBtn.Children(func() {
							smallText(m.ChatQueueResume(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
						})
						pressable(resumeBtn).OnClick(func() {
							if k.canWrite && !resumeBusy {
								a.resumeChatQueue(termID, cv)
							}
						})
					}
				})

				if k.collapsed {
					return
				}

				hline()
				ui.ScrollView().Style(
					style.Width(style.Fill),
					style.MaxHeight(sz(chatQueueTrayMaxH)),
				).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(4, 6), style.Gap(2)).Children(func() {
						thumbSz := sz(24)
						for rowIdx, item := range q.Items {
							it := item
							pos := rowIdx + 1
							busy := cv.isQueueBusy(it.ID)
							var imgAtts []rpc.SessionChatQueueAttachment
							for _, att := range it.Attachments {
								if att.IsImage {
									imgAtts = append(imgAtts, att)
								}
							}
							row := ui.Row().Key("chat-queue-row-"+it.ID).Style(
								style.Width(style.Fill),
								style.Padding(4, 6),
								style.Gap(8),
								style.Radius(rRow),
								style.Align(style.Center),
								style.Hover(style.Background(p.wash)),
								hoverColorTransition,
							)
							row.Children(func() {
								// 行内迷你缩略图（最多 3 张 + "+N" 徽章），零悬停弹层，点击直开大图预览。
								if len(imgAtts) > 0 {
									ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
										shown := min(len(imgAtts), chatQueueMaxVisibleThumbs)
										for ti := range shown {
											imgIdx := ti
											imgAtt := imgAtts[ti]
											bm := a.ensureChatQueueThumb(termID, cv, imgAtt)
											tile := ui.Box().Key("chat-queue-thumb-"+it.ID+"-"+strconv.Itoa(ti)).Style(
												style.Width(thumbSz),
												style.Height(thumbSz),
												style.Radius(rSmall),
												style.Background(p.code),
												style.BorderWidth(hairline),
												style.BorderColor(p.line),
												style.Overflow(style.Clip),
												style.Align(style.Center),
												style.Justify(style.Center),
												style.NoShrink(true),
											).Role(ui.RoleButton).Label(m.ChatLightboxTitle()).KeepFocus()
											tile.Children(func() {
												if bm != nil {
													ui.Image(bm).Fit(ui.Cover).Style(style.Width(thumbSz), style.Height(thumbSz))
												} else {
													styledIcon(iconImage, fsSmall, p.faint)
												}
											})
											pressable(tile).OnClick(func() {
												a.openChatQueueLightbox(termID, cv, it.ID, pos, imgIdx)
											})
										}
										if extra := len(imgAtts) - shown; extra > 0 {
											more := ui.Row().Key("chat-queue-more-"+it.ID).Style(
												style.MinWidth(thumbSz),
												style.Height(thumbSz),
												style.Padding(0, 4),
												style.Radius(rSmall),
												style.Background(p.fill),
												style.BorderWidth(hairline),
												style.BorderColor(p.line),
												style.Hover(style.Background(p.fillHi)),
												style.Align(style.Center),
												style.Justify(style.Center),
												style.NoShrink(true),
												hoverColorTransition,
											).Role(ui.RoleButton).Label(fmt.Sprintf("+%d", extra)).KeepFocus()
											more.Children(func() {
												ui.Text(fmt.Sprintf("+%d", extra)).Style(
													style.FontSize(fsSmall),
													style.FontWeight(style.Weight(fwMedium)),
													style.TextColor(style.Palette.TextMuted),
													style.FontFeatures("tnum"),
													style.SingleLine(true),
												)
											})
											pressable(more).OnClick(func() {
												a.openChatQueueLightbox(termID, cv, it.ID, pos, shown)
											})
										}
									})
								}

								// 单行摘要正文（纯图或纯文件回退为清晰计数说明）
								summary := oneLine(cmp.Or(it.Caption, it.RawText))
								summaryCol := style.Palette.Text
								if summary == "" {
									summaryCol = style.Palette.TextMuted
									if len(imgAtts) > 0 {
										summary = m.ChatQueueImageOnlyLabel(len(imgAtts))
									} else if len(it.Attachments) > 0 {
										summary = m.ChatQueueAttachmentsCount(len(it.Attachments))
									} else {
										summary = oneLine(it.Text)
									}
								}
								smallText(summary, summaryCol, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))

								// 右侧三个紧凑操作钮：→ 立即发送 / ✎ 移回编辑 / 🗑 删除
								ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
									sendBtn := chatActionIconButton(iconArrowRight, m.ChatQueueSendNow(), p.faint).
										Key("chat-queue-send-" + it.ID).Disabled(!k.canWrite || busy).KeepFocus()
									sendBtn.OnClick(func() {
										if k.canWrite && !busy {
											a.sendChatQueueItemNow(termID, cv, it.ID)
										}
									})
									editBtn := chatActionIconButton(iconPencil, m.ChatQueueEditRecall(), p.faint).
										Key("chat-queue-edit-" + it.ID).Disabled(!k.canWrite || busy).KeepFocus()
									editBtn.OnClick(func() {
										if k.canWrite && !busy {
											a.recallChatQueueItem(termID, cv, it.ID)
										}
									})
									rmBtn := chatActionIconButton(iconTrash, m.ChatQueueRemove(), p.faint).
										Key("chat-queue-rm-" + it.ID).Disabled(!k.canWrite || busy).KeepFocus()
									rmBtn.OnClick(func() {
										if k.canWrite && !busy {
											a.removeChatQueueItem(termID, cv, it.ID)
										}
									})
								})
							})
						}
					})
				})
			})
		})
	})
}

// --- 共享点击放大预览弹窗（Lightbox：供排队缩略图与输入区待发图片复用）

func (cv *sessionCardView) resolveLightboxImages() (imgs []chatLightboxEntry, queuePos int) {
	if cv == nil {
		return nil, 0
	}
	switch cv.lightbox.source {
	case chatLightboxQueue:
		if !cv.usingChatStore() {
			return nil, 0
		}
		q := cv.store.State().Queue
		for i, it := range q.Items {
			if it.ID != cv.lightbox.itemID {
				continue
			}
			for ai, att := range it.Attachments {
				if !att.IsImage {
					continue
				}
				var thumb *ui.Bitmap
				if cv.queueThumbs != nil {
					thumb = cv.queueThumbs[att.Path]
				}
				imgs = append(imgs, chatLightboxEntry{
					AttIndex:   ai,
					Path:       att.Path,
					Name:       cmp.Or(att.Name, filepath.Base(att.Path)),
					OwnedLocal: att.OwnedLocal,
					OnTarget:   att.OnTarget,
					Thumb:      thumb,
				})
			}
			return imgs, i + 1
		}
		return nil, 0
	case chatLightboxDraft:
		for ai, att := range cv.comp.atts {
			if !att.IsImage {
				continue
			}
			imgs = append(imgs, chatLightboxEntry{
				AttIndex:   ai,
				Path:       att.Path,
				Name:       cmp.Or(att.Name, filepath.Base(att.Path)),
				OwnedLocal: att.OwnedLocal,
				OnTarget:   att.OnTarget,
				Thumb:      att.Thumb,
			})
		}
		return imgs, 0
	default:
		return nil, 0
	}
}

func (a *app) openChatQueueLightbox(termID string, cv *sessionCardView, itemID string, queuePos, imgIdx int) {
	if cv == nil || itemID == "" {
		return
	}
	cv.initLightbox()
	cv.lightbox.open = true
	cv.lightbox.source = chatLightboxQueue
	cv.lightbox.itemID = itemID
	cv.lightbox.queuePos = queuePos
	cv.lightbox.index = max(0, imgIdx)
	cv.lightbox.fullPath = ""
	cv.lightbox.fullBitmap = nil
	cv.lightbox.fullErr = ""
	imgs, pos := cv.resolveLightboxImages()
	if len(imgs) == 0 {
		cv.closeLightbox()
		return
	}
	if pos > 0 {
		cv.lightbox.queuePos = pos
	}
	if cv.lightbox.index >= len(imgs) {
		cv.lightbox.index = len(imgs) - 1
	}
	cv.lightbox.openSig.Set(true)
	cv.bumpLightbox()
	a.ensureChatLightboxBitmap(termID, cv, imgs[cv.lightbox.index])
}

func (a *app) openChatDraftLightbox(termID string, cv *sessionCardView, imgIdx int) {
	if cv == nil {
		return
	}
	cv.initLightbox()
	cv.lightbox.open = true
	cv.lightbox.source = chatLightboxDraft
	cv.lightbox.itemID = ""
	cv.lightbox.queuePos = 0
	cv.lightbox.index = max(0, imgIdx)
	cv.lightbox.fullPath = ""
	cv.lightbox.fullBitmap = nil
	cv.lightbox.fullErr = ""
	imgs, _ := cv.resolveLightboxImages()
	if len(imgs) == 0 {
		cv.closeLightbox()
		return
	}
	if cv.lightbox.index >= len(imgs) {
		cv.lightbox.index = len(imgs) - 1
	}
	cv.lightbox.openSig.Set(true)
	cv.bumpLightbox()
	a.ensureChatLightboxBitmap(termID, cv, imgs[cv.lightbox.index])
}

func (a *app) stepChatLightbox(termID string, cv *sessionCardView, delta int) {
	if cv == nil || !cv.lightbox.open {
		return
	}
	imgs, _ := cv.resolveLightboxImages()
	if len(imgs) <= 1 {
		return
	}
	next := (cv.lightbox.index + delta) % len(imgs)
	if next < 0 {
		next += len(imgs)
	}
	cv.lightbox.index = next
	cv.lightbox.fullPath = ""
	cv.lightbox.fullBitmap = nil
	cv.lightbox.fullErr = ""
	cv.bumpLightbox()
	a.ensureChatLightboxBitmap(termID, cv, imgs[next])
}

func (a *app) selectChatLightboxIndex(termID string, cv *sessionCardView, idx int) {
	if cv == nil || !cv.lightbox.open {
		return
	}
	imgs, _ := cv.resolveLightboxImages()
	if idx < 0 || idx >= len(imgs) || idx == cv.lightbox.index {
		return
	}
	cv.lightbox.index = idx
	cv.lightbox.fullPath = ""
	cv.lightbox.fullBitmap = nil
	cv.lightbox.fullErr = ""
	cv.bumpLightbox()
	a.ensureChatLightboxBitmap(termID, cv, imgs[idx])
}

func decodeChatLightboxBytes(data []byte) (*ui.Bitmap, imageInfo, error) {
	if len(data) == 0 || len(data) > files.MaxSize {
		return nil, imageInfo{}, fmt.Errorf("empty or oversized image")
	}
	info := imageInfo{bytes: int64(len(data))}
	if cfg, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		if cfg.Width <= 0 || cfg.Height <= 0 ||
			cfg.Width > docImageMaxSide || cfg.Height > docImageMaxSide ||
			int64(cfg.Width)*int64(cfg.Height) > discThumbMaxSource {
			return nil, imageInfo{}, fmt.Errorf("image dimensions exceed preview limit")
		}
		info.w, info.h, info.format = cfg.Width, cfg.Height, format
	}
	pi, err := media.DecodeLargePreviewBytes(data, chatLightboxMaxPixels, imageBigPixels)
	if err != nil || pi.Img == nil {
		return nil, imageInfo{}, cmp.Or(err, fmt.Errorf("decode image failed"))
	}
	if info.w <= 0 {
		info.w = pi.Size.X
	}
	if info.h <= 0 {
		info.h = pi.Size.Y
	}
	if info.format == "" {
		info.format = pi.Format
	}
	info.alpha = !pi.Img.Opaque()
	if pi.Size.X*pi.Size.Y > imageBigPixels {
		debug.FreeOSMemory()
	}
	bm := ui.NewBitmap(pi.Img)
	bm.Pixelated()
	return bm, info, nil
}

func decodeChatLightboxFile(path string) (*ui.Bitmap, imageInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, imageInfo{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > files.MaxSize {
		return nil, imageInfo{}, fmt.Errorf("unreadable image file")
	}
	data, err := io.ReadAll(io.LimitReader(f, files.MaxSize+1))
	if err != nil || len(data) > files.MaxSize {
		return nil, imageInfo{}, fmt.Errorf("read image file failed")
	}
	return decodeChatLightboxBytes(data)
}

func (a *app) ensureChatLightboxBitmap(termID string, cv *sessionCardView, entry chatLightboxEntry) {
	if cv == nil || entry.Path == "" {
		return
	}
	if cv.lightbox.fullPath == entry.Path && (cv.lightbox.fullBitmap != nil || cv.lightbox.fullErr != "") {
		return
	}
	if cv.lightbox.loadingKey == entry.Path {
		return
	}
	r := a.request()
	if !r.current() {
		return
	}
	cv.lightbox.loadingKey = entry.Path
	cv.lightbox.fullErr = ""
	path := entry.Path
	onTarget := entry.OnTarget
	fallbackThumb := entry.Thumb
	var wsRoot string
	if w, _ := a.findTerminal(termID); w != nil {
		wsRoot = w.Path
	}

	go func() {
		chatThumbSem <- struct{}{}
		var bm *ui.Bitmap
		var info imageInfo
		var err error
		if r.client != nil && r.client.Remote && onTarget {
			if wsRoot != "" {
				if rel, relErr := filepath.Rel(wsRoot, path); relErr == nil && filepath.IsLocal(rel) {
					ctx, cancel := context.WithTimeout(a.windowContext(), 15*time.Second)
					data, _, readErr := r.client.ReadResource(ctx, wsRoot, filepath.ToSlash(rel), files.MaxSize)
					cancel()
					if readErr == nil {
						bm, info, err = decodeChatLightboxBytes(data)
					} else {
						err = readErr
					}
				} else if fallbackThumb != nil {
					bm = fallbackThumb
				} else {
					err = fmt.Errorf("remote temporary image preview unavailable")
				}
			} else if fallbackThumb != nil {
				bm = fallbackThumb
			} else {
				err = fmt.Errorf("remote temporary image preview unavailable")
			}
		} else {
			bm, info, err = decodeChatLightboxFile(path)
		}
		<-chatThumbSem
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv || !cv.lightbox.open {
				return
			}
			if cv.lightbox.loadingKey != path {
				return
			}
			cv.lightbox.loadingKey = ""
			cv.lightbox.fullPath = path
			if err != nil {
				cv.lightbox.fullBitmap = nil
				cv.lightbox.fullInfo = imageInfo{}
				cv.lightbox.fullErr = appL().ChatLightboxLoadError()
			} else {
				cv.lightbox.fullBitmap = bm
				cv.lightbox.fullInfo = info
				cv.lightbox.fullErr = ""
			}
			cv.bumpLightbox()
		})
	}()
}

func (a *app) canOpenChatLightboxInTab(termID string, entry chatLightboxEntry) bool {
	if entry.Path == "" {
		return false
	}
	if !a.remoteHost() || !entry.OnTarget {
		return true
	}
	w, _ := a.findTerminal(termID)
	if w == nil {
		w = a.workspace(a.selected)
	}
	if w == nil || w.Path == "" {
		return false
	}
	rel, err := filepath.Rel(w.Path, entry.Path)
	return err == nil && filepath.IsLocal(rel)
}

func (a *app) openChatLightboxInTab(termID string, cv *sessionCardView, entry chatLightboxEntry) {
	if cv != nil {
		cv.closeLightbox()
	}
	if entry.Path == "" {
		return
	}
	// 远端会话草稿里尚未上传的本机图片直接用本机默认应用打开，避免误发给远端文件预览报错。
	if a.remoteHost() && !entry.OnTarget {
		_ = mygo.Shell.OpenPath(entry.Path)
		return
	}
	w, _ := a.findTerminal(termID)
	if w == nil {
		w = a.workspace(a.selected)
	}
	if a.remoteHost() && entry.OnTarget {
		if w != nil && w.Path != "" {
			if rel, err := filepath.Rel(w.Path, entry.Path); err == nil && filepath.IsLocal(rel) {
				a.state.RightPanel = ""
				a.saveState()
				a.previewFile(w, entry.Path)
			}
		}
		return
	}
	if w == nil {
		_ = mygo.Shell.OpenPath(entry.Path)
		return
	}
	a.state.RightPanel = ""
	a.saveState()
	a.previewFile(w, entry.Path)
}

func (a *app) removeChatLightboxCurrentImage(termID string, cv *sessionCardView, entry chatLightboxEntry) {
	if cv == nil || !cv.lightbox.open {
		return
	}
	switch cv.lightbox.source {
	case chatLightboxDraft:
		idx := entry.AttIndex
		if idx >= 0 && idx < len(cv.comp.atts) {
			removed := cv.comp.atts[idx]
			if !a.remoteHost() && removed.OwnedLocal && removed.Path != "" {
				removeSafeLocalPasteTemp(removed.Path)
			}
			cv.comp.atts = slices.Delete(slices.Clone(cv.comp.atts), idx, idx+1)
			cv.bumpComp()
		}
		imgs, _ := cv.resolveLightboxImages()
		if len(imgs) == 0 {
			cv.closeLightbox()
			return
		}
		if cv.lightbox.index >= len(imgs) {
			cv.lightbox.index = len(imgs) - 1
		}
		cv.lightbox.fullPath = ""
		cv.lightbox.fullBitmap = nil
		cv.lightbox.fullErr = ""
		cv.bumpLightbox()
		a.ensureChatLightboxBitmap(termID, cv, imgs[cv.lightbox.index])
	case chatLightboxQueue:
		a.removeChatQueueAttachment(termID, cv, cv.lightbox.itemID, entry.AttIndex)
	}
}

func (a *app) chatImageLightbox(c *ui.Context, termID string, cv *sessionCardView) {
	cv.initLightbox()
	// 当用户点击遮罩或按 Esc 由 DialogBase 关闭弹窗时，同步释放内存中的大图位图。
	ui.Watch(cv.lightbox.openSig.Get, func(open, prev bool) {
		if prev && !open && cv.lightbox.open {
			cv.closeLightbox()
		}
	})
	// 若排队条在预览期间被外部修改、移出当前图或删空，在渲染外同步夹紧下标、加载新图或关闭弹窗。
	type lbWatchKey struct {
		card uint64
		comp uint64
	}
	ui.Watch(func() lbWatchKey {
		return lbWatchKey{
			card: a.sigs.cardViewSig().Get(),
			comp: cv.compSig.Get(),
		}
	}, func(_, _ lbWatchKey) {
		if !cv.lightbox.open {
			return
		}
		imgs, _ := cv.resolveLightboxImages()
		if len(imgs) == 0 {
			cv.closeLightbox()
			return
		}
		if cv.lightbox.index >= len(imgs) {
			cv.lightbox.index = len(imgs) - 1
		}
		if cv.lightbox.index < 0 {
			cv.lightbox.index = 0
		}
		cur := imgs[cv.lightbox.index]
		if cur.Path != cv.lightbox.fullPath && cur.Path != cv.lightbox.loadingKey {
			cv.lightbox.fullPath = ""
			cv.lightbox.fullBitmap = nil
			cv.lightbox.fullErr = ""
			cv.bumpLightbox()
			a.ensureChatLightboxBitmap(termID, cv, cur)
		}
	})

	ui.DialogBase(cv.lightbox.openSig, func(backdrop, panel ui.Element) {
		m := L()
		ui.Shortcut(0, ui.KeyLeft, func() {
			a.stepChatLightbox(termID, cv, -1)
		})
		ui.Shortcut(0, ui.KeyRight, func() {
			a.stepChatLightbox(termID, cv, 1)
		})

		backdrop.Key("chat-lightbox-backdrop").Style(
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Background(style.RGBA(0, 0, 0, 0.56)),
			style.Padding(24),
		)
		panel.Key("chat-lightbox-panel").Label(m.ChatLightboxTitle()).Style(
			style.Radius(rCard),
			style.Overflow(style.Clip),
			style.BorderWidth(hairline),
			style.BorderColor(func() style.Color { return colors(currentTheme(c)).line }),
			style.Background(func() style.Color { return colors(currentTheme(c)).band }),
		)
		elevFloat(panel)

		panel.Children(func() {
			type lbKey struct {
				rev      uint64
				cardRev  uint64
				compRev  uint64
				canWrite bool
				theme    *ui.Theme
				locale   string
				winW     int
				winH     int
			}
			ui.DynamicOn(func() lbKey {
				a.sigs.track()
				winSz := c.Size().Get()
				return lbKey{
					rev:      cv.lightbox.revSig.Get(),
					cardRev:  a.sigs.cardViewSig().Get(),
					compRev:  cv.compSig.Get(),
					canWrite: a.request().canWrite(),
					theme:    currentTheme(c),
					locale:   c.Locale(),
					winW:     int(math.Round(float64(winSz.Width))),
					winH:     int(math.Round(float64(winSz.Height))),
				}
			}, func(k lbKey) {
				if !cv.lightbox.open {
					return
				}
				imgs, pos := cv.resolveLightboxImages()
				if len(imgs) == 0 {
					return
				}
				idx := min(max(cv.lightbox.index, 0), len(imgs)-1)
				queuePos := cv.lightbox.queuePos
				if pos > 0 {
					queuePos = pos
				}
				cur := imgs[idx]
				_, pal := curPalette()
				msg := L()
				winW := max(float32(k.winW), 320)
				winH := max(float32(k.winH), 240)
				stageW := max(float32(math.Round(float64(winW*0.92))), 320)
				stageH := max(float32(math.Round(float64(winH*0.90))), 260)

				var displayBM *ui.Bitmap
				var displayInfo imageInfo
				if cv.lightbox.fullPath == cur.Path && cv.lightbox.fullBitmap != nil {
					displayBM = cv.lightbox.fullBitmap
					displayInfo = cv.lightbox.fullInfo
				} else if cur.Thumb != nil {
					displayBM = cur.Thumb
				}
				doc := cv.lightbox.syncMediaDoc(cur.Path, displayBM, displayInfo)
				if doc != nil {
					ui.Shortcut(ui.Cmd, ui.KeyEqual, func() { doc.zoomStep(true); cv.bumpLightbox() })
					ui.Shortcut(ui.Cmd, ui.KeyMinus, func() { doc.zoomStep(false); cv.bumpLightbox() })
					ui.Shortcut(ui.Cmd, ui.Key0, func() { doc.setZoom(0, 0, 0); cv.bumpLightbox() })
				}

				ui.Box().Key("chat-lightbox-stage").Style(
					style.Width(stageW),
					style.Height(stageH),
					style.Background(pal.band),
					style.Overflow(style.Clip),
				).Children(func() {
					switch {
					case doc != nil && displayBM != nil:
						a.mediaCanvasViewWith(doc, "chat-lb-canvas:"+cur.Path, doc.imgInfo.alpha, cv.bumpLightbox, func(pt *ui.Painter, dst ui.Rect, _ bool) {
							pt.ImageRegion(doc.img, ui.Rect{}, dst, ui.ImageOptions{})
						})
					case cv.lightbox.fullPath == cur.Path && cv.lightbox.fullErr != "":
						ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							smallText(cv.lightbox.fullErr, style.Palette.TextMuted)
						})
					default:
						ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								hexSpinner(fsSmall, style.Palette.Accent, msg.ChatLightboxLoading())
								smallText(msg.ChatLightboxLoading(), style.Palette.TextMuted)
							})
						})
					}

					// 右上角极简缩放与关闭浮条
					ui.Row().Key("chat-lightbox-header").Style(
						style.Position(style.Absolute),
						style.Top(12),
						style.Right(12),
						style.Padding(4, 6),
						style.Gap(2),
						style.Radius(rControl),
						style.Align(style.Center),
						style.Background(pal.card),
						style.BorderWidth(hairline),
						style.BorderColor(pal.line),
					).Children(func() {
						if doc != nil {
							pressable(iconButtonSized(iconZoomOut, msg.ImagesZoomOut(), compactBox(), smallIcon())).Key("chat-lb-zoom-out").OnClick(func() {
								doc.zoomStep(false)
								cv.bumpLightbox()
							})
							pct := 100
							if z := doc.curZoom(); z > 0 {
								pct = max(int(math.Round(float64(z*100))), 1)
							}
							ui.Text(fmt.Sprintf("%d%%", pct)).Style(
								style.MinWidth(42),
								style.TextAlign(style.Center),
								style.FontSize(fsSmall),
								style.FontFeatures("tnum"),
								style.TextColor(style.Palette.TextMuted),
							)
							pressable(iconButtonSized(iconZoomIn, msg.ImagesZoomIn(), compactBox(), smallIcon())).Key("chat-lb-zoom-in").OnClick(func() {
								doc.zoomStep(true)
								cv.bumpLightbox()
							})
							pressable(iconButtonSized(iconRefresh, msg.ImagesZoomReset(), compactBox(), smallIcon())).Key("chat-lb-zoom-reset").OnClick(func() {
								doc.setZoom(0, 0, 0)
								cv.bumpLightbox()
							})
							ui.Box().Style(style.Width(hairline), style.Height(14), style.Margin(0, 3), style.Background(pal.line))
						}
						pressable(iconButtonSized(iconClose, msg.CommonClose(), compactBox(), smallIcon())).
							Key("chat-lightbox-close").OnClick(func() {
							cv.closeLightbox()
						})
					})

					// 左右翻页浮钮
					if len(imgs) > 1 {
						navBtn := func(key string, ic *ui.SVG, label string, leftSide bool, onClick func()) {
							szBtn := sz(34)
							btn := ui.Row().Key(key).Style(
								style.Position(style.Absolute),
								style.Top((stageH-szBtn)/2),
								style.Width(szBtn),
								style.Height(szBtn),
								style.Radius(full(szBtn)),
								style.Background(pal.card.Alpha(0.92)),
								style.BorderWidth(hairline),
								style.BorderColor(pal.line),
								style.Hover(style.Background(pal.fillHi)),
								style.Align(style.Center),
								style.Justify(style.Center),
								hoverColorTransition,
							).Role(ui.RoleButton).Label(label).Tooltip(label)
							if leftSide {
								btn.Style(style.Left(14))
							} else {
								btn.Style(style.Right(14))
							}
							btn.Children(func() {
								styledIcon(ic, smallIcon(), style.Palette.Text)
							})
							pressable(btn).OnClick(onClick)
						}
						navBtn("chat-lightbox-prev", iconChevronLeft, msg.ChatLightboxPrev(), true, func() {
							a.stepChatLightbox(termID, cv, -1)
						})
						navBtn("chat-lightbox-next", iconChevron, msg.ChatLightboxNext(), false, func() {
							a.stepChatLightbox(termID, cv, 1)
						})
					}

					// 底部三栏对称浮坞（1fr auto 1fr）：中间缩略图条严格钉死水平中轴，切换图片零抖动。
					sourceText := msg.ChatLightboxDraftSource()
					if cv.lightbox.source == chatLightboxQueue {
						sourceText = msg.ChatLightboxQueueSource(max(queuePos, 1))
					}
					meta := ""
					if displayInfo.w > 0 && displayInfo.h > 0 {
						meta = imageMetaText(displayInfo)
					}
					ui.Box().Key("chat-lightbox-footer").Style(
						style.Position(style.Absolute),
						style.Bottom(14),
						style.Left(16),
						style.Right(16),
						style.Columns(style.Tracks(style.Fr(1), style.FitContent(), style.Fr(1))),
						style.Gap(12),
						style.Align(style.Center),
					).Children(func() {
						// 左栏：来源 + 页码 + 文件名（超出省略）+ 像素/格式/体积
						ui.Row().Style(style.MinWidth(0), style.Justify(style.Start), style.Align(style.Center)).Children(func() {
							ui.Row().Style(
								style.MaxWidth(style.Percent(100)),
								style.MinWidth(0),
								style.Padding(5, 10),
								style.Gap(8),
								style.Radius(999),
								style.Align(style.Center),
								style.Background(pal.card),
								style.BorderWidth(hairline),
								style.BorderColor(pal.line),
							).Children(func() {
								smallText(sourceText, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
								if len(imgs) > 1 {
									smallText(fmt.Sprintf("%d / %d", idx+1, len(imgs)), pal.faint, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
								}
								smallText(cur.Name, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
								if meta != "" {
									smallText(meta, pal.faint, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
								}
							})
						})

						// 中栏：缩略图条（严格居中）
						ui.Row().Style(style.Justify(style.Center), style.Align(style.Center)).Children(func() {
							if len(imgs) > 1 {
								stripSz := sz(32)
								ui.Row().Key("chat-lightbox-strip").Style(
									style.Padding(4, 6),
									style.Gap(6),
									style.Radius(999),
									style.Align(style.Center),
									style.Background(pal.card),
									style.BorderWidth(hairline),
									style.BorderColor(pal.line),
								).Children(func() {
									for si, item := range imgs {
										sIdx := si
										entry := item
										bm := entry.Thumb
										if bm == nil && cv.lightbox.source == chatLightboxQueue {
											bm = a.ensureChatQueueThumb(termID, cv, rpc.SessionChatQueueAttachment{
												Path:     entry.Path,
												Name:     entry.Name,
												IsImage:  true,
												OnTarget: entry.OnTarget,
											})
										}
										bCol := pal.line
										bw := float32(hairline)
										if sIdx == idx {
											bCol = style.Palette.Accent
											bw = 1.5
										}
										tile := ui.Box().Key("chat-lightbox-thumb-"+strconv.Itoa(sIdx)).Style(
											style.Width(stripSz),
											style.Height(stripSz),
											style.Radius(rSmall),
											style.Background(pal.code),
											style.BorderWidth(bw),
											style.BorderColor(bCol),
											style.Overflow(style.Clip),
											style.Align(style.Center),
											style.Justify(style.Center),
											style.NoShrink(true),
										).Role(ui.RoleButton).Label(fmt.Sprintf("#%d %s", sIdx+1, entry.Name))
										tile.Children(func() {
											if bm != nil {
												ui.Image(bm).Fit(ui.Cover).Style(style.Width(stripSz), style.Height(stripSz))
											} else {
												styledIcon(iconImage, fsSmall, pal.faint)
											}
										})
										pressable(tile).OnClick(func() {
											a.selectChatLightboxIndex(termID, cv, sIdx)
										})
									}
								})
							}
						})

						// 右栏：新标签打开 + 移除附件
						ui.Row().Style(style.MinWidth(0), style.Justify(style.End), style.Align(style.Center)).Children(func() {
							ui.Row().Style(
								style.Padding(4, 6),
								style.Gap(6),
								style.Radius(999),
								style.Align(style.Center),
								style.Background(pal.card),
								style.BorderWidth(hairline),
								style.BorderColor(pal.line),
							).Children(func() {
								if a.canOpenChatLightboxInTab(termID, cur) {
									pressable(compactButton(msg.ChatLightboxOpenInTab())).
										Key("chat-lightbox-open-tab").OnClick(func() {
										a.openChatLightboxInTab(termID, cv, cur)
									})
								}
								rmBusy := cv.lightbox.source == chatLightboxQueue && cv.isQueueBusy(cv.lightbox.itemID)
								rmBtn := ui.Row().Key("chat-lightbox-remove").Style(
									style.Height(sz(24)),
									style.Padding(0, 10),
									style.Radius(999),
									style.Background(style.Palette.Danger.Alpha(0.12)),
									style.BorderWidth(hairline),
									style.BorderColor(style.Palette.Danger.Alpha(0.30)),
									style.Hover(style.Background(style.Palette.Danger.Alpha(0.20))),
									style.Align(style.Center),
									style.Justify(style.Center),
									style.NoShrink(true),
									hoverColorTransition,
								).Role(ui.RoleButton).Label(msg.ChatLightboxRemoveImage()).Disabled(!k.canWrite || rmBusy)
								rmBtn.Children(func() {
									smallText(msg.ChatLightboxRemoveImage(), style.Palette.Danger, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
								})
								pressable(rmBtn).OnClick(func() {
									if k.canWrite && !rmBusy {
										a.removeChatLightboxCurrentImage(termID, cv, cur)
									}
								})
							})
						})
					})
				})
			})
		})
	})
}
