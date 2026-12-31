package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/url"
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
	"posse/internal/cheatsheet"
	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/media"
	"posse/internal/rpc"
	"posse/internal/skills"
	"posse/locales"
)

const (
	maxChatDrafts      = 64
	maxChatDraftBytes  = 32 << 10
	maxChatAttachments = 8
	chatDraftDebounce  = 350 * time.Millisecond
)

// 测试可替换的剪贴板文件/图片读取钩子，生产环境直接调用 mygo.Clipboard。
var (
	chatClipboardReadFiles = func() ([]string, error) { return mygo.Clipboard.ReadFiles() }
	chatClipboardReadImage = func() []byte { return mygo.Clipboard.ReadImage() }
)

type chatAttachment struct {
	ID         string
	Path       string
	Name       string
	IsImage    bool
	Thumb      *ui.Bitmap
	OwnedLocal bool // 本机粘贴生成的临时图片，在发送前被移除、取消或视图销毁时执行 os.Remove
	OnTarget   bool // 文件是否已落盘在目标主机（本机/远端粘贴图均为 true；远端文件框所选本机文件为 false）
}

type chatSlashItem struct {
	Insert string
	Name   string
	Args   string
	Desc   string
	Warn   bool
}

type chatComposerState struct {
	text           string
	textSig        *ui.Signal[string]
	inputEl        *ui.TextAreaElement
	atts           []chatAttachment
	cites          []string
	sending        bool
	stopping       bool
	err            string
	slashHot       int
	slashHotSig    *ui.Signal[int]
	slashSkipText  string // 按 Esc 或刚补全后的精确文本，文本发生任何变化即恢复补全
	slashAnimated  bool
	inputFocused   bool
	draftSaveStop  func()
	history        []string // 本会话已发送提示词历史（支持空输入 ↑/↓ 回溯）
	histIdx        int
	histSavedDraft string

	skills        []cheatsheet.Skill
	skillsLoaded  bool
	skillsLoading bool
	skillsAgent   string
	skillsDir     string

	// 底栏模型、思考深度、权限模式与上下文浮层运行时状态
	openPop          chatFooterPopKind
	popSig           *ui.Signal[chatFooterPopKind]
	popAnimated      bool
	popDismissedKind chatFooterPopKind
	popDismissedAt   time.Time
	modelQuery       string
	modelQuerySig    *ui.Signal[string]
	pendingModel     string
	pendingEffort    string
	pendingUntil     time.Time
	pendingStop      func()
	permSwitching    bool
	ctxLoading       bool
	ctxCompacting    bool
	ctxData          *rpc.SessionChatContextResult
	ctxErr           string
	ctxReqSeq        uint64
	ctxExpanded      map[string]bool
	ctxSig           *ui.Signal[uint64]
}

func (cv *sessionCardView) bumpComp() {
	if cv != nil && cv.compSig != nil {
		cv.compSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (cv *sessionCardView) initComposer(draft string) {
	if cv.compSig == nil {
		cv.compSig = ui.NewSignal(uint64(1))
	}
	if cv.comp.textSig == nil {
		cv.comp.text = draft
		cv.comp.textSig = ui.NewSignal(draft)
		cv.comp.histIdx = -1
	}
}

func (cv *sessionCardView) cancelComposerTimers() {
	if cv.comp.draftSaveStop != nil {
		cv.comp.draftSaveStop()
		cv.comp.draftSaveStop = nil
	}
	cv.cancelPendingModelTimer()
}

// isSafeLocalPasteTemp 仅允许清理本机临时目录下的普通 posse-paste-*.png 文件，
// 防止服务端或异常状态携带非临时路径时误删用户文件或符号链接。
func isSafeLocalPasteTemp(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "posse-paste-") || strings.ToLower(filepath.Ext(base)) != ".png" {
		return false
	}
	dir := filepath.Clean(filepath.Dir(path))
	tmp := filepath.Clean(os.TempDir())
	dirOK := dir == tmp
	if !dirOK {
		if rDir, err1 := filepath.EvalSymlinks(dir); err1 == nil {
			if rTmp, err2 := filepath.EvalSymlinks(tmp); err2 == nil && rDir == rTmp {
				dirOK = true
			}
		}
	}
	if !dirOK {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular()
}

func removeSafeLocalPasteTemp(path string) {
	if isSafeLocalPasteTemp(path) {
		_ = os.Remove(path)
	}
}

func removeOwnedLocalAttachments(atts []chatAttachment) {
	for _, att := range atts {
		if att.OwnedLocal && att.Path != "" {
			removeSafeLocalPasteTemp(att.Path)
		}
	}
}

func (cv *sessionCardView) cleanupOwnedAttachments() {
	removeOwnedLocalAttachments(cv.comp.atts)
	cv.comp.atts = nil
}

func (cv *sessionCardView) resetComposerRuntime() {
	cv.cancelPendingModelTimer()
	cv.comp.sending = false
	cv.comp.stopping = false
	cv.comp.err = ""
	cv.comp.cites = nil
	cv.comp.histIdx = -1
	cv.comp.histSavedDraft = ""
	cv.comp.skillsLoaded = false
	cv.comp.skillsLoading = false
	cv.comp.inputEl = nil
	cv.comp.openPop = chatPopNone
	cv.comp.popAnimated = false
	if cv.comp.popSig != nil {
		cv.comp.popSig.Set(chatPopNone)
	}
	cv.comp.modelQuery = ""
	if cv.comp.modelQuerySig != nil {
		cv.comp.modelQuerySig.Set("")
	}
	cv.comp.pendingModel = ""
	cv.comp.pendingEffort = ""
	cv.comp.pendingUntil = time.Time{}
	cv.comp.permSwitching = false
	cv.comp.ctxLoading = false
	cv.comp.ctxCompacting = false
	cv.comp.ctxData = nil
	cv.comp.ctxErr = ""
	cv.comp.ctxExpanded = nil
}

func (a *app) flushChatDraft(termID string, cv *sessionCardView) {
	if cv == nil || termID == "" {
		return
	}
	cv.cancelComposerTimers()
	txt := cv.comp.text
	if cv.comp.textSig != nil {
		txt = cv.comp.textSig.Peek()
		cv.comp.text = txt
	}
	a.saveChatDraftNow(termID, txt)
}

func (a *app) scheduleChatDraftSave(termID string, cv *sessionCardView) {
	if cv == nil || termID == "" {
		return
	}
	cv.cancelComposerTimers()
	c := a.uiContext()
	if c == nil {
		a.saveChatDraftNow(termID, cv.comp.text)
		return
	}
	cv.comp.draftSaveStop = c.After(chatDraftDebounce, func() {
		cv.comp.draftSaveStop = nil
		a.saveChatDraftNow(termID, cv.comp.text)
	})
}

func (a *app) saveChatDraftNow(termID, text string) {
	if a == nil || termID == "" {
		return
	}
	if strings.TrimSpace(text) == "" {
		if len(a.state.ChatDrafts) > 0 {
			if _, ok := a.state.ChatDrafts[termID]; ok {
				delete(a.state.ChatDrafts, termID)
				if len(a.state.ChatDrafts) == 0 {
					a.state.ChatDrafts = nil
				}
				a.saveStateFile()
			}
		}
		return
	}
	if len(text) > maxChatDraftBytes {
		text = truncateUTF8Bytes(text, maxChatDraftBytes)
	}
	if a.state.ChatDrafts[termID] == text {
		return
	}
	if a.state.ChatDrafts == nil {
		a.state.ChatDrafts = map[string]string{}
	}
	a.state.ChatDrafts[termID] = text
	if len(a.state.ChatDrafts) > maxChatDrafts {
		for id := range a.state.ChatDrafts {
			if id == termID {
				continue
			}
			if _, t := a.findTerminal(id); !canFlipCardMode(t) {
				delete(a.state.ChatDrafts, id)
				if len(a.state.ChatDrafts) <= maxChatDrafts {
					break
				}
			}
		}
		for id := range a.state.ChatDrafts {
			if len(a.state.ChatDrafts) <= maxChatDrafts {
				break
			}
			if id != termID {
				delete(a.state.ChatDrafts, id)
			}
		}
	}
	a.saveStateFile()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

// chatComposerDock 渲染对话视图底部的多行输入卡：
// 支持 Enter 发送 / Shift+Enter 换行 / ⌘Enter 中断发送 / Esc 停止、附件托盘与只读模型信息芯片。
// `/` 斜杠命令补全作为独立浮层锚定在阅读区底边，不撑动停靠区高度。
func (a *app) chatComposerDock(c *ui.Context, termID string, cv *sessionCardView, autoFocus bool) {
	cv.initComposer(a.state.ChatDrafts[termID])
	textSig := cv.comp.textSig

	a.ensureChatSlashSkills(termID, cv)

	a.transcriptColumn(func() {
		card := ui.Column().Key("chat-composer-card:"+termID).Style(style.Padding(8, 12, 6, 12), style.Gap(6), style.MinWidth(0))
		chatComposerCardSurface(card)
		card.Children(func() {
			// 待发送引用条
			a.chatCiteStrip(cv)

			// 附件托盘（仅订阅 compSig，增删附件不重建输入框）
			a.chatAttachmentTray(termID, cv)

			// 错误或只读提示条
			a.chatComposerNotice(termID, cv)

			// 主多行输入框：Lines(1, 9) 自增高，稳定挂载一次，避免打字或流式更新重建导致焦点/IME 丢失
			placeholder := func() string {
				a.sigs.track()
				ag := ""
				if _, t := a.findTerminal(termID); t != nil {
					ag = agentTitle(t.Agent)
				}
				return L().ChatComposerPlaceholder(cmp.Or(ag, "Agent"))
			}
			in := ui.TextAreaBase(textSig).Placeholder(placeholder).Lines(1, 9)
			in.Key("chat-composer-input:"+termID).Label(placeholder).Style(
				style.MinHeight(sz(28)),
				style.FontSize(fsBody),
				style.Margin(0, -12, 0, 0),
				style.Padding(2, 12, 2, 0),
			)
			in.TextRanges(func() []ui.TextRange {
				a.sigs.track()
				cv.compSig.Get()
				return a.chatSlashInputRanges(c, termID, cv, textSig.Get())
			})
			if autoFocus && a.request().canWrite() {
				in.AutoFocus()
			}
			in.OnFocus(func(focused bool) {
				if cv.comp.inputFocused != focused {
					cv.comp.inputFocused = focused
					cv.bumpComp()
				}
			})
			cv.comp.inputEl = in
			ui.OnCleanup(func() {
				if cv.comp.inputEl == in {
					cv.comp.inputEl = nil
					cv.comp.inputFocused = false
				}
			})
			in.OnChange(func() {
				txt := textSig.Peek()
				cv.comp.text = txt
				if cv.comp.histIdx >= 0 && (cv.comp.histIdx >= len(cv.comp.history) || txt != cv.comp.history[cv.comp.histIdx]) {
					cv.comp.histIdx = -1
					cv.comp.histSavedDraft = ""
				}
				if cv.comp.slashSkipText != "" && txt != cv.comp.slashSkipText {
					cv.comp.slashSkipText = ""
				}
				if cv.comp.err != "" {
					cv.comp.err = ""
				}
				cv.bumpComp()
				a.scheduleChatDraftSave(termID, cv)
			})
			a.bindShortcutIn(in.Element, "sendMessage", func() {
				if in.Composing() {
					return
				}
				stopFirst := a.chatTerminalTurnActive(termID)
				a.sendChatComposer(termID, cv, stopFirst)
			})
			in.OnTextKey(func(k ui.TextKey) bool {
				txt := k.Text()
				if k.Key == ui.KeyEscape && k.Mods == 0 {
					if a.linkCard != nil && (a.linkCard.term == "" || a.linkCard.term == termID) {
						a.linkCard = nil
						a.markDirty()
						return true
					}
					if cv.termPeekOpen {
						a.closeChatTermPeek(cv)
						return true
					}
					if cv.findOpen {
						a.closeChatFind(cv)
						return true
					}
				}
				if items := a.chatSlashItems(c, termID, cv, txt); len(items) > 0 {
					switch k.Key {
					case ui.KeyUp:
						if cv.comp.slashHot > 0 {
							cv.comp.slashHot--
						} else {
							cv.comp.slashHot = len(items) - 1
						}
						cv.setSlashHot(cv.comp.slashHot)
						return true
					case ui.KeyDown:
						cv.comp.slashHot = (cv.comp.slashHot + 1) % len(items)
						cv.setSlashHot(cv.comp.slashHot)
						return true
					case ui.KeyTab, ui.KeyEnter:
						if k.Mods == 0 {
							idx := min(max(cv.comp.slashHot, 0), len(items)-1)
							item := items[idx]
							// 用 TextKey.Replace 直接替换全文，保证光标自动落在新命令末尾而非卡在词中。
							k.Replace(0, utf8.RuneCountInString(txt), item.Insert)
							cv.comp.text = item.Insert
							cv.setSlashHot(0)
							cv.comp.slashSkipText = item.Insert
							cv.bumpComp()
							a.scheduleChatDraftSave(termID, cv)
							return true
						}
					case ui.KeyEscape:
						cv.comp.slashSkipText = txt
						cv.bumpComp()
						return true
					}
				}
				// 输入框为空且存在挂起权限审批卡时，优先承接 ↑/↓/←/→/Enter 与 1–4 快捷审批。
				if strings.TrimSpace(txt) == "" && len(cv.comp.atts) == 0 && len(cv.comp.cites) == 0 && cv.chatHasPendingPermissions() {
					if a.handleChatPermKey(termID, cv, k.Key, k.Mods) {
						return true
					}
				}
				if k.Mods == 0 {
					switch k.Key {
					case ui.KeyUp:
						if cv.stepChatHistory(k, -1) {
							cv.bumpComp()
							a.scheduleChatDraftSave(termID, cv)
							return true
						}
					case ui.KeyDown:
						if cv.stepChatHistory(k, 1) {
							cv.bumpComp()
							a.scheduleChatDraftSave(termID, cv)
							return true
						}
					}
				}
				if k.Key == ui.KeyEscape && k.Mods == 0 {
					if strings.TrimSpace(txt) == "" && a.chatTerminalWorking(termID) {
						a.stopChatGeneration(termID, cv)
						return true
					}
					return false
				}
				if k.Key == ui.KeyEnter && k.Mods == 0 {
					// OnTextKey 在 IME 组合选词时不触发，保证中文选词按回车不误发；Shift+Enter 放行换行。
					// 运行中或等待审批时按回车自动入队，空闲时直接发送。
					if strings.TrimSpace(txt) != "" || len(cv.comp.atts) > 0 || len(cv.comp.cites) > 0 {
						cv.comp.text = txt
						textSig.Set(txt)
						a.submitChatComposer(termID, cv)
					}
					return true
				}
				return false
			})
			in.OnPaste(func(text string) bool {
				if paths := matchCopiedClipboardFiles(text); len(paths) > 0 {
					if a.attachChatComposerPaths(termID, cv, paths) {
						return true
					}
				}
				if text != "" {
					return false
				}
				png := chatClipboardReadImage()
				if len(png) == 0 {
					return false
				}
				a.pasteChatComposerImage(termID, cv, png)
				return true
			})

			// 底部工具栏：左侧幽灵附件按钮 + 无底色模型芯片，右侧等宽上下文用量 + 圆形发送箭头
			a.chatComposerFooterBar(c, termID, cv)
		})
		a.chatSlashFloatingOverlay(c, card, termID, cv)
	})
}

func (a *app) chatCiteStrip(cv *sessionCardView) {
	c := ui.Current()
	type citeKey struct {
		rev    uint64
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() citeKey {
		return citeKey{
			rev:    cv.compSig.Get(),
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
	}, func(_ citeKey) {
		if len(cv.comp.cites) == 0 {
			return
		}
		_, p := curPalette()
		m := L()
		ui.Column().Key("chat-cite-strip").Style(style.Width(style.Fill), style.Gap(4)).Label(m.ChatQuoteHeader()).Children(func() {
			for i, cite := range cv.comp.cites {
				idx := i
				ui.Row().Key("chat-cite-"+strconv.Itoa(i)).Style(
					style.Width(style.Fill),
					style.Padding(4, 6),
					style.Gap(8),
					style.Radius(rRow),
					style.Background(p.wash),
					style.Align(style.Center),
				).Children(func() {
					accentBar(2, style.Palette.Accent)
					smallText(cite, style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(cite)
					pressable(iconButtonSized(iconClose, m.CommonRemove(), miniBox(), fsSmall)).OnClick(func() {
						if idx >= 0 && idx < len(cv.comp.cites) {
							cv.comp.cites = slices.Delete(slices.Clone(cv.comp.cites), idx, idx+1)
							cv.bumpComp()
						}
					})
				})
			}
		})
	})
}

func (a *app) chatAttachmentTray(termID string, cv *sessionCardView) {
	c := ui.Current()
	type attKey struct {
		rev    uint64
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() attKey {
		return attKey{
			rev:    cv.compSig.Get(),
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
	}, func(_ attKey) {
		if len(cv.comp.atts) == 0 {
			return
		}
		_, p := curPalette()
		m := L()
		thumbSize := sz(48)
		imgIdx := 0
		ui.Row().Key("chat-att-tray").Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
			for i, att := range cv.comp.atts {
				idx := i
				removeAtt := func() {
					if idx >= 0 && idx < len(cv.comp.atts) {
						removed := cv.comp.atts[idx]
						if !a.remoteHost() && removed.OwnedLocal && removed.Path != "" {
							removeSafeLocalPasteTemp(removed.Path)
						}
						cv.comp.atts = slices.Delete(slices.Clone(cv.comp.atts), idx, idx+1)
						cv.bumpComp()
					}
				}
				if att.IsImage {
					curImgIdx := imgIdx
					imgIdx++
					tile := ui.Box().Key("chat-att-"+att.ID).Style(
						style.Width(thumbSize),
						style.Height(thumbSize),
						style.Radius(rControl),
						style.Background(p.code),
						style.BorderWidth(hairline),
						style.BorderColor(p.line),
						style.Overflow(style.Clip),
						style.NoShrink(true),
					)
					tile.Children(func() {
						// 图片预览点击区与右上角删除按钮同级分离，点击删除绝不误开大图预览弹窗。
						openHit := ui.Box().Key("chat-att-open-"+att.ID).Style(
							style.Position(style.Absolute),
							style.Top(0),
							style.Right(0),
							style.Bottom(0),
							style.Left(0),
							style.Align(style.Center),
							style.Justify(style.Center),
						).Role(ui.RoleButton).Label(m.ChatLightboxTitle())
						openHit.Children(func() {
							if att.Thumb != nil {
								ui.Image(att.Thumb).Fit(ui.Cover).Style(style.Width(thumbSize), style.Height(thumbSize))
							} else {
								styledIcon(iconImage, iconSize, p.faint)
							}
						})
						pressable(openHit).OnClick(func() {
							a.openChatDraftLightbox(termID, cv, curImgIdx)
						})

						rm := ui.Row().Key("chat-att-rm-"+att.ID).Style(
							style.Position(style.Absolute),
							style.Top(2),
							style.Right(2),
							style.Width(miniBox()),
							style.Height(miniBox()),
							style.Radius(full(miniBox())),
							style.Background(p.raised),
							style.BorderWidth(hairline),
							style.BorderColor(p.line),
							style.Align(style.Center),
							style.Justify(style.Center),
						).Role(ui.RoleButton).Label(m.CommonRemove())
						rm.Children(func() {
							styledIcon(iconClose, fsSmall, style.Palette.Text)
						})
						pressable(rm).OnClick(removeAtt)
					})
					continue
				}
				ui.Row().Key("chat-att-"+att.ID).Style(
					style.Gap(4),
					style.Padding(2, 4, 2, 8),
					style.Radius(rRow),
					style.Background(p.wash),
					style.BorderWidth(hairline),
					style.BorderColor(p.line),
					style.Align(style.Center),
				).Children(func() {
					fileGlyph(att.Path, fsSmall)
					ui.Text(att.Name).Style(style.FontSize(fsSmall), style.MaxLines(1), style.MaxWidth(180)).Tooltip(att.Path)
					pressable(iconButtonSized(iconClose, m.CommonRemove(), miniBox(), fsSmall)).OnClick(removeAtt)
				})
			}
		})
	})
}

func (a *app) chatComposerNotice(termID string, cv *sessionCardView) {
	type noticeKey struct {
		readOnly bool
		errMsg   string
		theme    *ui.Theme
		locale   string
	}
	c := ui.Current()
	ui.DynamicOn(func() noticeKey {
		a.sigs.track()
		cv.compSig.Get()
		return noticeKey{
			readOnly: !a.request().canWrite(),
			errMsg:   cv.comp.err,
			theme:    currentTheme(c),
			locale:   c.Locale(),
		}
	}, func(k noticeKey) {
		if !k.readOnly && k.errMsg == "" {
			return
		}
		m := L()
		_, p := curPalette()
		if k.readOnly {
			ui.Row().Key("chat-readonly-note").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				styledIcon(iconLock, fsSmall, p.honey)
				smallText(m.ChatComposerReadOnly(), p.honey, style.Grow(1), style.Shrink(1), style.MinWidth(0))
			})
			return
		}
		ui.Row().Key("chat-send-err").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			smallText(k.errMsg, style.Palette.Danger, style.Grow(1), style.Shrink(1), style.MinWidth(0))
			if strings.Contains(k.errMsg, m.ChatComposerMultilineNoBracket()) {
				pressable(compactButton(m.CardFlipToTerminal())).OnClick(func() {
					a.setCardMode(termID, false)
				})
			}
			pressable(iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall)).OnClick(func() {
				cv.comp.err = ""
				cv.bumpComp()
			})
		})
	})
}

func (a *app) chatComposerFooterBar(c *ui.Context, termID string, cv *sessionCardView) {
	ui.Row().Key("chat-composer-footer").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		// 左侧：幽灵附件按钮 + 交互式模型/思考深度/权限模式芯片
		ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4), style.Align(style.Center)).Children(func() {
			pressable(iconButtonSized(iconPaperclip, L().ChatComposerAttach(), compactBox(), smallIcon())).
				Key("chat-attach-btn").
				Disabled(func() bool {
					a.sigs.track()
					return !a.request().canWrite()
				}).
				OnClick(func() {
					a.pickChatAttachments(termID, cv)
				})
			a.chatModelPicker(c, termID, cv)
			a.chatEffortPicker(c, termID, cv)
			a.chatPermissionChip(c, termID, cv)
		})

		// 右侧：交互式上下文用量浮层入口 + 圆形停止/发送按钮（对齐 agy：运行态空输入只显示红方块停止，有输入时停止与入队箭头并排）
		ui.Row().Key("chat-composer-actions").Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			a.chatContextControl(c, termID, cv)
			type sendKey struct {
				sending     bool
				stopping    bool
				working     bool
				shouldQueue bool
				canWrite    bool
				hasInput    bool
				theme       *ui.Theme
				locale      string
			}
			ui.DynamicOn(func() sendKey {
				a.sigs.track()
				a.sigs.cardViewSig().Get()
				cv.compSig.Get()
				txt := cv.comp.textSig.Get()
				return sendKey{
					sending:     cv.comp.sending,
					stopping:    cv.comp.stopping,
					working:     a.chatTerminalWorking(termID),
					shouldQueue: a.chatShouldQueueSubmit(termID, cv),
					canWrite:    a.request().canWrite(),
					hasInput:    strings.TrimSpace(txt) != "" || len(cv.comp.atts) > 0 || len(cv.comp.cites) > 0,
					theme:       currentTheme(c),
					locale:      c.Locale(),
				}
			}, func(k sendKey) {
				m := L()
				submitLabel := m.ChatComposerSend()
				if k.shouldQueue {
					submitLabel = m.ChatComposerEnqueue()
				}
				if k.working {
					stopTip := m.ChatComposerStop()
					if k.stopping {
						stopTip = m.ChatStopping()
					}
					stopBtn := chatStopCircle(m.ChatComposerStop(), stopTip, k.stopping, !k.canWrite || k.stopping)
					stopBtn.Key("chat-stop-btn").OnClick(func() {
						if k.canWrite && !k.stopping {
							a.stopChatGeneration(termID, cv)
						}
					})
					if k.hasInput {
						enqBtn := chatSendCircle(submitLabel, submitLabel, !k.canWrite || k.sending)
						enqBtn.Key("chat-send-btn").OnClick(func() {
							a.submitChatComposer(termID, cv)
						})
					}
					return
				}
				sendBtn := chatSendCircle(submitLabel, submitLabel, !k.canWrite || k.sending || !k.hasInput)
				sendBtn.Key("chat-send-btn").OnClick(func() {
					a.submitChatComposer(termID, cv)
				})
			})
		})
	})
}

func (a *app) chatTerminalWorking(termID string) bool {
	_, t := a.findTerminal(termID)
	if t == nil || !t.Running || t.AgentState == nil {
		return false
	}
	return t.AgentState.Status == agent.StatusWorking
}

func (a *app) chatTerminalWaiting(termID string) bool {
	_, t := a.findTerminal(termID)
	if t == nil || !t.Running || t.AgentState == nil {
		return false
	}
	return t.AgentState.Status == agent.StatusWaiting
}

// chatShouldQueueSubmit 决定普通 Enter / 点击提交是入队还是直发：
// 仅当目标常驻进程宣告支持 session.chat.queue.v1，且处于运行/等待审批或仍有未暂停待发排队项时才入队；
// 等待后台子任务（statusTasks）或后台等待（BackgroundWait）时主会话输入框本身空闲，保持直接发送。
func (a *app) chatShouldQueueSubmit(termID string, cv *sessionCardView) bool {
	if !a.canUseChatQueue() {
		return false
	}
	if a.chatTerminalTurnActive(termID) {
		return true
	}
	if cv != nil && cv.chatHasPendingPermissions() {
		return true
	}
	if cv != nil && cv.usingChatStore() {
		q := cv.store.State().Queue
		if !q.Paused && len(q.Items) > 0 {
			return true
		}
	}
	return false
}

// submitChatComposer 按当前运行态与远端能力自动路由：支持队列且繁忙/有未暂停队列时入队，否则直接发送。
func (a *app) submitChatComposer(termID string, cv *sessionCardView) {
	if a.chatShouldQueueSubmit(termID, cv) {
		a.enqueueChatComposer(termID, cv)
		return
	}
	a.sendChatComposer(termID, cv, false)
}

// chatTerminalTurnActive 报告终端当前轮次是否尚未结束（含运行中与等待审批/交互态），
// 用于步骤时间线保活露尾、避免审批暂停时误把本轮提前封口。
func (a *app) chatTerminalTurnActive(termID string) bool {
	_, t := a.findTerminal(termID)
	if t == nil || !t.Running || t.AgentState == nil {
		return false
	}
	return t.AgentState.Status == agent.StatusWorking || t.AgentState.Status == agent.StatusWaiting
}

// --- / 斜杠命令补全（独立浮层锚定在阅读区底边，不挤压停靠区与消息列表）

func (a *app) ensureChatSlashSkills(termID string, cv *sessionCardView) {
	w, term := a.findTerminal(termID)
	if term == nil || term.Agent == "" {
		return
	}
	dir := term.Dir
	if dir == "" && w != nil {
		dir = w.Path
	}
	if cv.comp.skillsLoading {
		return
	}
	if cv.comp.skillsLoaded && cv.comp.skillsAgent == term.Agent && cv.comp.skillsDir == dir {
		return
	}
	cv.comp.skillsLoading = true
	cv.comp.skillsAgent = term.Agent
	cv.comp.skillsDir = dir
	ag := term.Agent
	agyDir, agyDirs := term.AntigravityDir, slices.Clone(term.AntigravityDirs)
	r := a.request()
	remote := a.remoteHost()
	go func() {
		var info cheatsheet.TerminalInfo
		var invokeErr error
		if remote {
			ctx, cancel := context.WithTimeout(a.windowContext(), 8*time.Second)
			invokeErr = r.invoke(ctx, "terminal.cheatsheet", map[string]string{"terminal": termID, "agent": ag}, &info)
			cancel()
		} else {
			info.Skills = cheatsheet.AvailableSkills(skills.Options{
				Home:            homeDir,
				Dir:             dir,
				AntigravityDir:  agyDir,
				AntigravityDirs: agyDirs,
			}, ag)
		}
		a.updateScoped(nil, func() {
			if !r.current() || cv.comp.skillsAgent != ag || cv.comp.skillsDir != dir {
				return
			}
			cv.comp.skillsLoading = false
			// 仅在拉取成功时标记 loaded，远端瞬时失败后允许后续自动重试。
			if invokeErr == nil {
				cv.comp.skillsLoaded = true
				cv.comp.skills = info.Skills
			}
			cv.bumpComp()
		})
	}()
}

func (a *app) chatSlashItems(c *ui.Context, termID string, cv *sessionCardView, text string) []chatSlashItem {
	if (cv.comp.slashSkipText != "" && text == cv.comp.slashSkipText) || !strings.HasPrefix(text, "/") || strings.ContainsAny(text, " \t\n\r") {
		return nil
	}
	_, term := a.findTerminal(termID)
	if term == nil || term.Agent == "" {
		return nil
	}
	q := strings.ToLower(strings.TrimPrefix(text, "/"))
	var out []chatSlashItem
	seen := map[string]bool{}
	add := func(it chatSlashItem) {
		key := strings.ToLower(it.Name)
		if seen[key] {
			return
		}
		if q != "" && !strings.Contains(strings.ToLower(strings.TrimPrefix(it.Name, "/")), q) &&
			!strings.Contains(strings.ToLower(it.Desc), q) {
			return
		}
		seen[key] = true
		out = append(out, it)
	}
	if sheet, ok := cheatsheet.For(term.Agent, c.Locale()); ok {
		for _, sec := range sheet.Sections {
			if sec.Kind != cheatsheet.KindCommand && sec.Kind != cheatsheet.KindSkill {
				continue
			}
			for _, it := range sec.Items {
				if !strings.HasPrefix(it.Name, "/") {
					continue
				}
				ins := cheatsheet.Insert(sec.Kind, it)
				if ins == "" {
					continue
				}
				add(chatSlashItem{Insert: ins, Name: it.Name, Args: it.Args, Desc: it.Desc, Warn: it.Warn})
			}
		}
	}
	for _, sk := range cv.comp.skills {
		name := "/" + strings.TrimPrefix(sk.Name, "/")
		add(chatSlashItem{Insert: name + " ", Name: name, Desc: sk.Description})
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

func (a *app) applyChatSlashItem(termID string, cv *sessionCardView, item chatSlashItem) {
	setChatComposerTextAtEnd(cv, item.Insert)
	cv.comp.slashHot = 0
	cv.comp.slashSkipText = item.Insert
	if in := cv.comp.inputEl; in != nil && in.Valid() {
		in.Focus()
	}
	cv.bumpComp()
	a.scheduleChatDraftSave(termID, cv)
}

func (a *app) chatSlashLookup(c *ui.Context, termID string, cv *sessionCardView, cmd string) (found bool, warn bool) {
	if !strings.HasPrefix(cmd, "/") || len(cmd) <= 1 {
		return false, false
	}
	_, term := a.findTerminal(termID)
	if term == nil || term.Agent == "" {
		return false, false
	}
	if sheet, ok := cheatsheet.For(term.Agent, c.Locale()); ok {
		for _, sec := range sheet.Sections {
			if sec.Kind != cheatsheet.KindCommand && sec.Kind != cheatsheet.KindSkill {
				continue
			}
			for _, it := range sec.Items {
				if strings.EqualFold(it.Name, cmd) {
					return true, it.Warn
				}
			}
		}
	}
	for _, sk := range cv.comp.skills {
		name := "/" + strings.TrimPrefix(sk.Name, "/")
		if strings.EqualFold(name, cmd) {
			return true, false
		}
	}
	return false, false
}

func (cv *sessionCardView) ensureSlashHotSig() *ui.Signal[int] {
	if cv.comp.slashHotSig == nil {
		cv.comp.slashHotSig = ui.NewSignal(cv.comp.slashHot)
	}
	return cv.comp.slashHotSig
}

func (cv *sessionCardView) setSlashHot(idx int) {
	cv.comp.slashHot = idx
	if cv.comp.slashHotSig != nil {
		cv.comp.slashHotSig.Set(idx)
	}
}

// chatSlashInputRanges 在斜杠命令回填或输入完整 /cmd 后，为开头的 /命令 前缀叠上柔和胶囊高亮，与后续参数清晰区分。
// 排除绝对路径（/Users/...）、双斜杠（//）以及按 Esc 取消补全的残缺前缀（/hel）。
func (a *app) chatSlashInputRanges(c *ui.Context, termID string, cv *sessionCardView, text string) []ui.TextRange {
	if !strings.HasPrefix(text, "/") {
		return nil
	}
	endByte := strings.IndexAny(text, " \t\n\r")
	hasSep := endByte >= 0
	cmd := text
	if hasSep {
		cmd = text[:endByte]
	}
	if len(cmd) <= 1 || strings.Contains(cmd[1:], "/") {
		return nil
	}
	known, warn := a.chatSlashLookup(c, termID, cv, cmd)
	if !known && !hasSep {
		return nil
	}
	t, p := curPalette()
	fg, bg := t.Accent, p.tint
	if warn {
		fg, bg = p.honey, soft(t, p.honey)
	}
	return []ui.TextRange{{
		Start:      0,
		End:        utf8.RuneCountInString(cmd),
		Color:      fg,
		Weight:     style.Weight(fwMedium),
		Background: bg,
		Radius:     rSmall,
		PaddingX:   4,
		Font:       monoFont,
	}}
}

// chatSlashFloatingOverlay 用 ui.AttachTo 将斜杠补全浮层直接锚定在输入框卡片正上方，
// 仅在输入框获焦且无其他浮层/灯箱打开时挂载；KeepFocus 防止点选失焦，hot 独立信号避免上下切换重建 ScrollView。
func (a *app) chatSlashFloatingOverlay(c *ui.Context, anchor ui.Element, termID string, cv *sessionCardView) {
	hotSig := cv.ensureSlashHotSig()
	type slashKey struct {
		active   bool
		focused  bool
		text     string
		skipText string
		skills   int
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() slashKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		if cv.findOpenSig != nil {
			cv.findOpenSig.Get()
		}
		if cv.termPeekOpenSig != nil {
			cv.termPeekOpenSig.Get()
		}
		if cv.comp.popSig != nil {
			cv.comp.popSig.Get()
		}
		txt := ""
		if cv.comp.textSig != nil {
			txt = cv.comp.textSig.Get()
		}
		focused := cv.comp.inputFocused || (cv.comp.inputEl != nil && cv.comp.inputEl.Valid() && cv.comp.inputEl.Focused())
		blocked := cv.termPeekOpen || cv.findOpen || cv.lightbox.open || cv.comp.openPop != chatPopNone || a.linkCard != nil
		return slashKey{
			active:   cv.usingChatStore() && !blocked,
			focused:  focused,
			text:     txt,
			skipText: cv.comp.slashSkipText,
			skills:   len(cv.comp.skills),
			theme:    currentTheme(c),
			locale:   c.Locale(),
		}
	}, func(k slashKey) {
		if !k.active || !k.focused {
			cv.comp.slashAnimated = false
			return
		}
		items := a.chatSlashItems(c, termID, cv, k.text)
		if len(items) == 0 {
			cv.comp.slashAnimated = false
			return
		}
		if cv.comp.slashHot >= len(items) {
			cv.setSlashHot(0)
		}
		_, p := curPalette()
		dismiss := func() {
			cv.comp.slashSkipText = k.text
			cv.comp.slashAnimated = false
			cv.bumpComp()
		}
		ui.AttachTo(anchor, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: 6, MatchWidth: true}, func(panel ui.Element) {
			panel.Key("chat-slash-popover").KeepFocus().Role(ui.RolePopup).Style(
				style.Padding(6),
				style.Gap(2),
				style.Cursor(style.CursorDefault),
			)
			floatingOnce(panel, &cv.comp.slashAnimated)
			panel.OnPressOutside(dismiss)
			panel.OverlayShortcut(0, ui.KeyEscape, dismiss)
			panel.OnShortcut(0, ui.KeyEscape, dismiss)
			panel.Children(func() {
				ui.Row().Style(style.Padding(2, 8), style.Align(style.Center)).Children(func() {
					smallText(L().ChatSlashTitle(), p.faint, style.FontWeight(style.Weight(fwMedium)))
				})
				ui.ScrollView().Style(style.MaxHeight(220)).Children(func() {
					ui.Column().Style(style.Gap(2)).Children(func() {
						for i, it := range items {
							idx := i
							item := it
							row := ui.Row().Key("slash-item-"+item.Name).KeepFocus().Style(
								style.Padding(6, 8),
								style.Gap(8),
								style.Radius(rRow),
								style.Align(style.Center),
								style.Background(func() style.Color {
									if hotSig.Get() == idx {
										return p.wash
									}
									return style.Transparent
								}),
								style.Hover(style.Background(p.wash)),
								hoverColorTransition,
							).Role(ui.RoleButton).Label(item.Name)
							ui.Watch(hotSig.Get, func(_, cur int) {
								if cur == idx && row.Valid() {
									row.ScrollIntoView(ui.ScrollIntoViewOptions{})
								}
							})
							row.Children(func() {
								nameCol := style.Palette.Text
								if item.Warn {
									nameCol = p.honey
								}
								smallText(item.Name, nameCol, style.Font(monoFont), style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
								if item.Args != "" {
									smallText(item.Args, p.faint, style.Font(monoFont), style.NoShrink(true))
								}
								if item.Desc != "" {
									smallText(item.Desc, style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
								}
							})
							row.OnClick(func() {
								a.applyChatSlashItem(termID, cv, item)
							})
						}
					})
				})
			})
		})
	})
}

// --- 附件上传与选择

// chatThumbSem 限制对话输入卡附件缩略图后台解码的并发度，避免批量选图瞬间拉高内存峰值（PM-006）。
var chatThumbSem = make(chan struct{}, 2)

func decodeChatAttachmentThumbBytes(data []byte) *ui.Bitmap {
	if len(data) == 0 || len(data) > files.MaxSize {
		return nil
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		if cfg.Width <= 0 || cfg.Height <= 0 ||
			cfg.Width > docImageMaxSide || cfg.Height > docImageMaxSide ||
			int64(cfg.Width)*int64(cfg.Height) > discThumbMaxSource {
			return nil
		}
	}
	pi, err := media.DecodeLargePreviewBytes(data, 128*128, imageBigPixels)
	if err != nil || pi.Img == nil {
		return nil
	}
	if pi.Size.X*pi.Size.Y > imageBigPixels {
		debug.FreeOSMemory()
	}
	return ui.NewBitmap(pi.Img)
}

func decodeChatAttachmentThumbFile(path string) *ui.Bitmap {
	// 以 O_NONBLOCK 打开并核对普通文件与大小上限，拦截 FIFO 阻塞与超限整文件读取。
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > files.MaxSize {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, files.MaxSize+1))
	if err != nil || len(data) > files.MaxSize {
		return nil
	}
	return decodeChatAttachmentThumbBytes(data)
}

func (a *app) pasteChatComposerImage(termID string, cv *sessionCardView, png []byte) {
	r := a.request()
	if !r.mayWrite() {
		return
	}
	if len(cv.comp.atts) >= maxChatAttachments {
		cv.comp.err = appL().DiscTooManyAttachments(maxChatAttachments)
		cv.bumpComp()
		return
	}
	if len(png) > files.MaxSize {
		cv.comp.err = appL().AppPasteImageError(errtext.Text(rpc.Errorf(rpc.CodeBadRequest, "file exceeds the maximum size of %d bytes", files.MaxSize)))
		cv.bumpComp()
		return
	}
	data := bytes.Clone(png)
	// 本机模式（即使带 Desktop 租约身份）落盘在本机临时目录，移除/取消时由本机清理；
	// 远端模式经 PasteImage 已直接落盘在目标主机，OnTarget 恒为 true，发送时绝不再二次 PasteFile。
	ownedLocal := r.client == nil || !r.client.Remote
	directLocal := r.client == nil || (!r.client.Remote && r.client.Desktop == nil)
	ctx, cancel := context.WithTimeout(a.windowContext(), 2*time.Minute)
	go func() {
		defer cancel()
		var path string
		var err error
		if directLocal {
			path, err = files.PasteImage(ctx, data)
		} else {
			path, err = r.client.PasteImage(ctx, data)
		}
		var thumb *ui.Bitmap
		if err == nil {
			chatThumbSem <- struct{}{}
			thumb = decodeChatAttachmentThumbBytes(data)
			<-chatThumbSem
		}
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv || cv.mounted <= 0 || !a.isCardMode(termID) {
				if ownedLocal && path != "" {
					removeSafeLocalPasteTemp(path)
				}
				return
			}
			if err != nil {
				cv.comp.err = appL().AppPasteImageError(errtext.Text(err))
				cv.bumpComp()
				return
			}
			if len(cv.comp.atts) >= maxChatAttachments {
				if ownedLocal && path != "" {
					removeSafeLocalPasteTemp(path)
				}
				return
			}
			cv.comp.atts = append(slices.Clone(cv.comp.atts), chatAttachment{
				ID:         fmt.Sprintf("att-%d", time.Now().UnixNano()),
				Path:       path,
				Name:       filepath.Base(path),
				IsImage:    true,
				Thumb:      thumb,
				OwnedLocal: ownedLocal,
				OnTarget:   true,
			})
			cv.bumpComp()
		})
	}()
}

// matchCopiedClipboardFiles 判断剪贴板是否包含从访达、飞书截图/录屏等复制的本地文件；
// 仅当文本为空，或文本逐行仅为这些文件的文件名/完整路径/file URI 时才返回文件列表，
// 避免在编辑器或文档里连带复制了一段正文时误把正文当文件吞掉。
func matchCopiedClipboardFiles(text string) []string {
	paths, err := chatClipboardReadFiles()
	if err != nil || len(paths) == 0 {
		return nil
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return paths
	}
	lines := strings.FieldsFunc(trimmed, func(r rune) bool { return r == '\n' || r == '\r' })
	if len(lines) != len(paths) {
		return nil
	}
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		p := paths[i]
		if line == filepath.Base(p) || line == p || line == shellQuote(p) || line == shellEscape(p) {
			continue
		}
		if strings.HasPrefix(line, "file://") {
			if u, uerr := url.Parse(line); uerr == nil && u.Path == p {
				continue
			}
		}
		return nil
	}
	return paths
}

// filterValidChatAttachmentPaths 校验本地文件路径（仅收普通文件；远端模式限制单文件大小），返回有效路径与首个错误提示。
func filterValidChatAttachmentPaths(paths []string, remote bool, m locales.Messages) (valid []string, errText string) {
	for _, p := range paths {
		fi, statErr := os.Stat(p)
		if statErr != nil || !fi.Mode().IsRegular() {
			continue
		}
		if remote && fi.Size() > files.MaxSize {
			if errText == "" {
				errText = m.AppPasteFileError(errtext.Text(rpc.Errorf(rpc.CodeBadRequest, "file exceeds the maximum size of %d bytes", files.MaxSize)))
			}
			continue
		}
		valid = append(valid, p)
	}
	return valid, errText
}

// attachChatComposerPaths 将本地文件列表（粘贴、拖拽或文件选择）加入会话输入框附件栏。
// 返回 true 表示已接管处理（新增了附件、命中去重或给出了容量/上限错误）。
func (a *app) attachChatComposerPaths(termID string, cv *sessionCardView, paths []string) bool {
	if a == nil || cv == nil || len(paths) == 0 {
		return false
	}
	r := a.request()
	if !r.mayWrite() || !r.current() || a.cardViews[termID] != cv || cv.mounted <= 0 || !a.isCardMode(termID) {
		return false
	}
	m := appL()
	remote := r.client != nil && r.client.Remote
	valid, errText := filterValidChatAttachmentPaths(paths, remote, m)
	return a.applyChatAttachmentPaths(r, termID, cv, valid, errText, remote, m)
}

func (a *app) applyChatAttachmentPaths(r appRequest, termID string, cv *sessionCardView, paths []string, errText string, remote bool, m locales.Messages) bool {
	if errText != "" {
		cv.comp.err = errText
	}
	if len(paths) == 0 {
		if errText != "" {
			cv.bumpComp()
			return true
		}
		return false
	}
	next := slices.Clone(cv.comp.atts)
	type thumbJob struct {
		id   string
		path string
	}
	var jobs []thumbJob
	for _, p := range paths {
		if slices.ContainsFunc(next, func(it chatAttachment) bool { return it.Path == p }) {
			continue
		}
		if len(next) >= maxChatAttachments {
			cv.comp.err = m.DiscTooManyAttachments(maxChatAttachments)
			break
		}
		ext := strings.ToLower(filepath.Ext(p))
		isImg := ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp"
		attID := fmt.Sprintf("att-%d-%d", time.Now().UnixNano(), len(next))
		next = append(next, chatAttachment{
			ID:         attID,
			Path:       p,
			Name:       filepath.Base(p),
			IsImage:    isImg,
			OwnedLocal: false,
			OnTarget:   !remote,
		})
		if isImg {
			jobs = append(jobs, thumbJob{id: attID, path: p})
		}
	}
	cv.comp.atts = next
	cv.bumpComp()

	// 仅对截断后保留的新增图片启动受限并发的后台缩略图解码。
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
	return true
}

func (a *app) pickChatAttachments(termID string, cv *sessionCardView) {
	m := appL()
	r := a.request()
	if !r.mayWrite() {
		return
	}
	remote := r.client != nil && r.client.Remote
	var errText string
	a.inDialog(func() []string {
		paths, err := openDialog(mygo.OpenDialogOptions{Parent: a.win, Title: m.DiscAttachTitle(), ButtonLabel: m.DiscAttach(), Multiple: true})
		if err != nil || len(paths) == 0 {
			return nil
		}
		var valid []string
		valid, errText = filterValidChatAttachmentPaths(paths, remote, m)
		return valid
	}, func(paths []string) {
		if !r.current() || a.cardViews[termID] != cv || cv.mounted <= 0 || !a.request().canWrite() {
			return
		}
		a.applyChatAttachmentPaths(r, termID, cv, paths, errText, remote, m)
	})
}

// --- 消息发送、未知结果核验、补发回车与停止生成

// buildChatPayload 按附件逐项显式以空格分隔格式化路径（避免多张 shellSafe 图片路径粘连），
// 并在非括号粘贴的单行场景下以空格连接附件与正文，避免单行带图消息被误拦。
func buildChatPayload(text string, atts []chatAttachment, paths []string, bracketed bool) string {
	var attTokens []string
	for i, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		isImg := i < len(atts) && atts[i].IsImage
		if isImg {
			attTokens = append(attTokens, shellEscape(p))
		} else {
			attTokens = append(attTokens, shellQuote(p))
		}
	}
	attStr := strings.Join(attTokens, " ")
	trimmed := strings.TrimSpace(text)
	switch {
	case attStr == "":
		return trimmed
	case trimmed == "":
		return attStr
	case !bracketed && !strings.Contains(trimmed, "\n"):
		return attStr + " " + trimmed
	default:
		return attStr + "\n" + trimmed
	}
}

func (a *app) sendChatComposer(termID string, cv *sessionCardView, stopFirst bool) {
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
	// 进入新一轮提问时，立即让上一轮停靠在底部的 Todo 条平滑退场（该轮清单已归档到对应轮次尾注）。
	if cv.todoLastSig != 0 {
		cv.stopTodoAutoHide()
		cv.todoDismissedSig = cv.todoLastSig
		cv.todoCollapsed = true
		a.markCardViewDirty()
	}

	st := cv.store.State()
	ag := st.Agent
	expectedSID := st.SessionID
	if _, term := a.findTerminal(termID); term != nil {
		if ag == "" {
			ag = term.Agent
		}
		if expectedSID == "" {
			expectedSID = sessionID(*term)
		}
	}
	bracketed := st.Meta == nil || st.Meta.Bracketed

	localPaths := make([]string, 0, len(atts))
	var previewImages []string
	imageCount := 0
	for _, att := range atts {
		localPaths = append(localPaths, att.Path)
		if att.IsImage {
			imageCount++
			if !r.client.Remote {
				previewImages = append(previewImages, att.Path)
			}
		}
	}
	previewPayload := buildChatPayload(sendText, atts, localPaths, bracketed)

	// 客户端前置校验：终端未开启括号粘贴时拒绝多行消息并提示切回终端或单行发送。
	if !bracketed && strings.Contains(previewPayload, "\n") {
		cv.comp.err = appL().ChatComposerMultilineNoBracket()
		cv.bumpComp()
		return
	}

	// 清空输入框并乐观入列（不落盘的纯斜杠命令跳过乐观气泡，避免悬停 20s 兜底）。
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

	reqID := fmt.Sprintf("chat-%d-%d", time.Now().UnixNano(), chatSendSeq.Add(1))
	store := cv.store
	sendID := ""
	if !(agent.IsSlashCommand(ag, sendText) && len(atts) == 0) {
		sendID = store.SendWithAttachmentsCount(previewPayload, sendText, reqID, previewImages, imageCount)
		if cv.listEl != nil && cv.listEl.Valid() {
			cv.listEl.ScrollToEnd()
		}
	}

	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
		defer cancel()

		finalPaths := localPaths
		if r.client.Remote && len(atts) > 0 {
			uploaded := make([]string, 0, len(atts))
			for _, att := range atts {
				if att.OnTarget {
					uploaded = append(uploaded, att.Path)
					continue
				}
				rp, err := r.client.PasteFile(ctx, att.Path)
				if err != nil {
					a.finishChatSendError(r, termID, cv, store, sendID, rawText, atts, cites, err)
					return
				}
				uploaded = append(uploaded, rp)
			}
			finalPaths = uploaded
		}

		payload := buildChatPayload(sendText, atts, finalPaths, bracketed)
		if sendID != "" && payload != previewPayload {
			store.UpdateSendPayload(sendID, payload)
		}
		_, err := r.client.SessionChatSend(ctx, rpc.SessionChatSendParams{
			Terminal:          termID,
			Text:              payload,
			Enter:             true,
			StopFirst:         stopFirst,
			ExpectedSessionID: expectedSID,
			RequestID:         reqID,
		})
		if err != nil {
			var re *rpc.Error
			if errors.As(err, &re) && re.Code == rpc.CodeOutcomeUnknown {
				a.resolveUnknownChatSend(r, termID, cv, store, sendID, rawText, atts, cites, re)
				return
			}
			a.finishChatSendError(r, termID, cv, store, sendID, rawText, atts, cites, err)
			return
		}
		if sendID != "" {
			store.Sent(sendID)
		}
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			cv.comp.sending = false
			cv.bumpComp()
		})
	}()
}

func formatChatQuotedText(cites []string, text string) string {
	if len(cites) == 0 {
		return text
	}
	var b strings.Builder
	for i, c := range cites {
		if i > 0 {
			b.WriteString("\n\n")
		}
		for li, line := range strings.Split(strings.TrimSpace(c), "\n") {
			if li > 0 {
				b.WriteByte('\n')
			}
			b.WriteString("> ")
			b.WriteString(line)
		}
	}
	trimmed := strings.TrimSpace(text)
	if trimmed != "" {
		b.WriteString("\n\n")
		b.WriteString(trimmed)
	}
	return b.String()
}

// resolveUnknownChatSend 在写 RPC 断连且结果未知（outcome_unknown）时先查 desktop.operation 确认真实终态，
// 绝不盲目重发造成重复注入。
func (a *app) resolveUnknownChatSend(r appRequest, termID string, cv *sessionCardView, store *chatStore, sendID, rawText string, atts []chatAttachment, cites []string, re *rpc.Error) {
	var ref rpc.DesktopOperationRef
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &ref) == nil && rpc.ValidDesktopOperationRef(ref) && r.client != nil {
		ctx, cancel := context.WithTimeout(a.windowContext(), 5*time.Second)
		op, opErr := r.client.DesktopOperationStatus(ctx, ref)
		cancel()
		if opErr == nil && op.State == "done" {
			if op.Error == nil {
				if sendID != "" {
					store.Sent(sendID)
				}
				a.updateScoped(nil, func() {
					if !r.current() || a.cardViews[termID] != cv {
						return
					}
					cv.comp.sending = false
					cv.bumpComp()
				})
				return
			}
			a.finishChatSendError(r, termID, cv, store, sendID, rawText, atts, cites, op.Error)
			return
		}
	}
	// 终态仍不明确：保留乐观气泡并启动 linger 核验，提示用户确认后再决定是否重发。
	if sendID != "" {
		store.Sent(sendID)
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

func (a *app) finishChatSendError(r appRequest, termID string, cv *sessionCardView, store *chatStore, sendID, rawText string, atts []chatAttachment, cites []string, err error) {
	if sendID != "" {
		store.Unsend(sendID)
	}
	a.updateScoped(nil, func() {
		_, term := a.findTerminal(termID)
		live := r.current() && a.cardViews[termID] == cv && canFlipCardMode(term)
		cv.comp.sending = false
		if !live {
			removeOwnedLocalAttachments(atts)
			return
		}
		cv.comp.err = errtext.Text(err)
		// 无论发送在途期间用户是否继续输入，都合并恢复失败正文与附件，绝不丢草稿或泄漏临时图片。
		curText := cv.comp.text
		if cv.comp.textSig != nil {
			curText = cv.comp.textSig.Peek()
		}
		restored := rawText
		if strings.TrimSpace(curText) != "" {
			if strings.TrimSpace(rawText) != "" {
				restored = strings.TrimRight(rawText, "\n") + "\n" + curText
			} else {
				restored = curText
			}
		}
		if restored != curText {
			cv.comp.text = restored
			if cv.comp.textSig != nil {
				cv.comp.textSig.Set(restored)
			}
			a.scheduleChatDraftSave(termID, cv)
		}
		if len(cites) > 0 {
			mergedCites := append(slices.Clone(cites), cv.comp.cites...)
			if len(mergedCites) > 3 {
				mergedCites = mergedCites[:3]
			}
			cv.comp.cites = mergedCites
		}
		if len(atts) > 0 {
			merged := slices.Clone(atts)
			for _, cur := range cv.comp.atts {
				if !slices.ContainsFunc(merged, func(it chatAttachment) bool { return it.Path == cur.Path }) {
					merged = append(merged, cur)
				}
			}
			if len(merged) > maxChatAttachments {
				removeOwnedLocalAttachments(merged[maxChatAttachments:])
				merged = merged[:maxChatAttachments]
			}
			cv.comp.atts = merged
		}
		cv.bumpComp()
	})
}

// resendChatEnter 对超时核验发现滞留在终端输入框的 Unconfirmed 气泡补发一次回车提交。
func (a *app) resendChatEnter(termID string, cv *sessionCardView) {
	if cv == nil || !cv.usingChatStore() {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	expectedSID := cv.store.State().SessionID
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		defer cancel()
		_, err := r.client.SessionChatSend(ctx, rpc.SessionChatSendParams{
			Terminal:          termID,
			Keys:              []string{"Enter"},
			ExpectedSessionID: expectedSID,
		})
		if err != nil {
			a.updateScoped(nil, func() {
				if !r.current() || a.cardViews[termID] != cv {
					return
				}
				cv.comp.err = errtext.Text(err)
				cv.bumpComp()
			})
		}
	}()
}

// stopChatGeneration 向正在工作的 Agent 终端发送对应中断键（Grok 为 Ctrl-C，其余为 Escape）中止当前生成。
func (a *app) stopChatGeneration(termID string, cv *sessionCardView) {
	if cv == nil || !cv.usingChatStore() || cv.comp.stopping {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	cv.comp.stopping = true
	cv.bumpComp()
	a.markCardViewDirty()
	st := cv.store.State()
	expectedSID := st.SessionID
	ag := st.Agent
	if ag == "" {
		if _, t := a.findTerminal(termID); t != nil {
			ag = t.Agent
		}
	}
	stopKey := agent.SendPolicyFor(ag).StopKeyName()
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		defer cancel()
		_, err := r.client.SessionChatSend(ctx, rpc.SessionChatSendParams{
			Terminal:          termID,
			Keys:              []string{stopKey},
			ExpectedSessionID: expectedSID,
		})
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			cv.comp.stopping = false
			if err != nil {
				cv.comp.err = errtext.Text(err)
			}
			cv.bumpComp()
			a.markCardViewDirty()
		})
	}()
}
