package app

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

// 本文件承载与 *app、*sessionCardView、*discDetail 完全解耦的桌面端共享对话 UI 原语。
// 所有数据、请求回调、本地路径判断、任务查找与动效辅助均由配置结构体显式注入，
// 严禁在原语内部直接捕获 a.request() 或检查 a.remoteHost()，以保证机器人本机路由隔离。

const chatTaskEndedRetainTTL = 10 * time.Minute

func chatWidgetPalette(th *ui.Theme) (*ui.Theme, palette) {
	if th != nil {
		return th, colors(th)
	}
	return curPalette()
}

func chatWidgetMessages(msg *locales.Messages) locales.Messages {
	if msg != nil {
		return *msg
	}
	return L()
}

func chatCenteredColumn(maxWidth float32, fn func()) {
	if maxWidth <= 0 {
		fn()
		return
	}
	ui.Box().Style(
		style.Width(style.Fill),
		style.Align(style.Center),
		style.Padding(0, 24),
	).Children(func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.MaxWidth(maxWidth),
			style.MinWidth(0),
		).Children(fn)
	})
}

func chatWidgetChevron(fn func(key string, open bool, size float32, col style.Color) ui.Element, key string, open bool, size float32, col style.Color) {
	if fn != nil {
		fn(key, open, size, col)
		return
	}
	ic := iconChevron
	if open {
		ic = iconDown
	}
	styledIcon(ic, size, col)
}

// setTextAreaTextAtEnd 同步更新多行输入框正文并把光标移到文本末尾；
// 当 focus 为 true 时在更新选区后聚焦输入框，供活跃会话与机器人输入卡的召回编辑、片段插入与斜杠命令共用。
// 输入框处于 IME 组合态时必须无条件经 ReplaceText 清理预编辑缓冲，防止后续 SetTextSelection 误提交未上屏拼音。
func setTextAreaTextAtEnd(in *ui.TextAreaElement, textSig *ui.Signal[string], next string, focus bool) {
	if in != nil && in.Valid() {
		if in.Composing() || textSig == nil || textSig.Peek() != next {
			in.ReplaceText(0, math.MaxInt, next)
		}
		if textSig != nil && textSig.Peek() != next {
			textSig.Set(next)
		}
		end := utf8.RuneCountInString(next)
		in.SetTextSelection(end, end)
		if focus {
			in.Focus()
		}
		return
	}
	if textSig != nil && textSig.Peek() != next {
		textSig.Set(next)
	}
}

// chatTaskLinkFrom 基于显式注入的任务查找与点击回调构造 mdView.taskLink，
// 供活跃会话、历史会话与后续机器人会话共用，独立于 codeFileLink 与远端主机判断。
func chatTaskLinkFrom[T any](lookup func(id string) *T, onOpen func(taskID string)) func(string) func() {
	if lookup == nil || onOpen == nil {
		return nil
	}
	return func(taskID string) func() {
		if lookup(taskID) == nil {
			return nil
		}
		id := taskID
		return func() { onOpen(id) }
	}
}

// --- 1. 输入卡右下圆形发送 ↑ 与红方块停止 ■ 按钮组合

type chatCircleActionButtonsConfig struct {
	KeyPrefix    string // 默认 "chat" -> "chat-stop-btn" / "chat-send-btn"
	Working      bool
	Stopping     bool
	Sending      bool
	CanWrite     bool
	HasInput     bool
	SubmitLabel  string
	StopLabel    string
	StopTip      string
	Theme        *ui.Theme
	ReduceMotion bool
	Msg          *locales.Messages
	OnStop       func()
	OnSubmit     func()
}

// chatCircleActionButtons 渲染输入卡右下角的圆形发送（↑）与红方块停止（■）动作组：
// 运行态空输入单显红方块停止，运行态有输入时红方块与发送箭头并排，空闲态单显发送箭头。
func chatCircleActionButtons(cfg chatCircleActionButtonsConfig) {
	t, _ := chatWidgetPalette(cfg.Theme)
	prefix := cmp.Or(cfg.KeyPrefix, "chat")
	submitLabel := cfg.SubmitLabel
	stopLabel := cfg.StopLabel
	stopTip := cfg.StopTip
	if submitLabel == "" || stopLabel == "" || stopTip == "" {
		m := chatWidgetMessages(cfg.Msg)
		if submitLabel == "" {
			submitLabel = m.ChatComposerSend()
		}
		if stopLabel == "" {
			stopLabel = m.ChatComposerStop()
		}
		if stopTip == "" {
			stopTip = stopLabel
			if cfg.Stopping {
				stopTip = m.ChatStopping()
			}
		}
	}
	if cfg.Working {
		stopBtn := chatStopCircleWith(t, cfg.ReduceMotion, stopLabel, stopTip, cfg.Stopping, !cfg.CanWrite || cfg.Stopping)
		stopBtn.Key(prefix + "-stop-btn").OnClick(func() {
			if cfg.CanWrite && !cfg.Stopping && cfg.OnStop != nil {
				cfg.OnStop()
			}
		})
		if cfg.HasInput {
			enqBtn := chatSendCircleWith(t, submitLabel, submitLabel, !cfg.CanWrite || cfg.Sending)
			enqBtn.Key(prefix + "-send-btn").OnClick(func() {
				if cfg.CanWrite && !cfg.Sending && cfg.OnSubmit != nil {
					cfg.OnSubmit()
				}
			})
		}
		return
	}
	sendBtn := chatSendCircleWith(t, submitLabel, submitLabel, !cfg.CanWrite || cfg.Sending || !cfg.HasInput)
	sendBtn.Key(prefix + "-send-btn").OnClick(func() {
		if cfg.CanWrite && !cfg.Sending && cfg.HasInput && cfg.OnSubmit != nil {
			cfg.OnSubmit()
		}
	})
}

// --- 2. 无边框行内「正在处理」状态条

type chatInlineWorkingConfig struct {
	Key          string // 默认 "chat-inline-working"
	Status       string // agent.StatusWorking | statusTasks | statusBackground
	Stopping     bool
	MaxWidth     float32       // >0 时按居中版心约束
	StatusLine   func() string // 可选：在局部 DynamicOn 内读取动态单行状态文案
	Theme        *ui.Theme
	ReduceMotion bool
	Msg          *locales.Messages
}

// chatInlineWorkingStrip 渲染对话流末尾的无边框轻量「正在处理」行。
func chatInlineWorkingStrip(cfg chatInlineWorkingConfig) {
	if cfg.Status == "" {
		return
	}
	t, p := chatWidgetPalette(cfg.Theme)
	m := chatWidgetMessages(cfg.Msg)
	key := cmp.Or(cfg.Key, "chat-inline-working")

	var primary string
	switch {
	case cfg.Stopping:
		primary = m.ChatStopping()
	case cfg.Status == statusTasks:
		primary = m.CardStatusWaitingTasks()
	case cfg.Status == statusBackground:
		primary = m.CardStatusBackground()
	default:
		primary = m.ChatStatusProcessing()
	}

	chatCenteredColumn(cfg.MaxWidth, func() {
		ui.Row().Key(key).Style(
			style.Width(style.Fill),
			style.Height(sz(26)),
			style.Gap(6),
			style.Align(style.Center),
		).Children(func() {
			statusGlyphElementWith(t, cfg.ReduceMotion, cfg.Status, fsSmall)
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Children(func() {
				if cfg.StatusLine != nil {
					ui.DynamicOn(func() string {
						if cfg.Stopping {
							return primary
						}
						if line := oneLine(cfg.StatusLine()); line != "" {
							return primary + " · " + line
						}
						return primary
					}, func(label string) {
						smallText(label, p.faint, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					})
				} else {
					smallText(primary, p.faint, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				}
			})
		})
	})
}

// --- 3. 排队消息独立圆角托盘

type chatQueueTrayThumb struct {
	Bitmap *ui.Bitmap
	Label  string
}

type chatQueueTrayItem struct {
	ID           string
	Summary      string
	SummaryMuted bool
	SourceTag    string // 可选：来源轻标（如飞书/手机/桌面）
	Thumbs       []chatQueueTrayThumb
	Busy         bool
	HideSendNow  bool
	HideEdit     bool
	HideRemove   bool
}

type chatQueueTrayConfig struct {
	Items            []chatQueueTrayItem
	Paused           bool
	PauseReason      string
	PauseError       string
	Waiting          bool
	Subtitle         string // 非空时覆盖默认状态副标题
	Collapsed        bool
	CanWrite         bool
	ResumeBusy       bool
	MaxWidth         float32 // >0 时按居中版心约束
	Theme            *ui.Theme
	Msg              *locales.Messages
	OnToggleCollapse func()
	OnResume         func()
	OnOpenThumb      func(itemID string, pos int, imgIdx int)
	OnSendNow        func(itemID string)
	OnEdit           func(itemID string)
	OnRemove         func(itemID string)
}

// chatQueueTrayView 渲染独立完整圆角（rCard）排队消息托盘：
// 折叠头、数量徽章、状态副标题、暂停态淡强调底圆胶囊「继续发送」、行内左侧最多 3 张 24×24 缩略图 + "+N"、
// 中间可选来源轻标 + 单行正文、右侧按回调可选显隐的 → / ✎ / 🗑 单色图标。
func chatQueueTrayView(cfg chatQueueTrayConfig) {
	if len(cfg.Items) == 0 {
		return
	}
	t, p := chatWidgetPalette(cfg.Theme)
	m := chatWidgetMessages(cfg.Msg)
	cardBg := p.wash
	if t != nil && t.Dark {
		cardBg = p.raised
	}

	sub := cfg.Subtitle
	subCol := p.faint
	if sub == "" {
		sub = m.ChatQueueSubtitleWorking()
		switch {
		case cfg.Paused && cfg.PauseReason == "send_failed":
			sub = m.ChatQueueSubtitleFailed()
			if detail := oneLine(cfg.PauseError); detail != "" {
				sub += " · " + detail
			}
			subCol = style.Palette.Danger
		case cfg.Paused:
			sub = m.ChatQueueSubtitlePaused()
			subCol = p.honey
		case cfg.Waiting:
			sub = m.ChatQueueSubtitleWaiting()
		}
	} else if cfg.Paused {
		if cfg.PauseReason == "send_failed" {
			subCol = style.Palette.Danger
		} else {
			subCol = p.honey
		}
	}

	chatCenteredColumn(cfg.MaxWidth, func() {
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
			ui.Row().Key("chat-queue-header").Style(
				style.Width(style.Fill),
				style.Padding(6, 12),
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
					if cfg.Collapsed {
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
						ui.Text(strconv.Itoa(len(cfg.Items))).Style(
							style.FontSize(fsSmall),
							style.FontWeight(style.Weight(fwMedium)),
							style.TextColor(style.Palette.TextMuted),
							style.FontFeatures("tnum"),
							style.SingleLine(true),
						)
					})
					smallText(sub, subCol, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				})
				if cfg.OnToggleCollapse != nil {
					pressable(toggle).OnClick(cfg.OnToggleCollapse)
				}

				if cfg.Paused && cfg.OnResume != nil {
					resumeBtn := ui.Row().Key("chat-queue-resume").Style(
						style.Height(sz(22)),
						style.Padding(0, 8),
						style.Radius(full(sz(22))),
						style.Background(chatAccentPillBg),
						style.Hover(style.Background(chatAccentPillHoverBg)),
						style.Align(style.Center),
						style.Justify(style.Center),
						style.NoShrink(true),
						hoverColorTransition,
					).Role(ui.RoleButton).Label(m.ChatQueueResume()).Disabled(!cfg.CanWrite || cfg.ResumeBusy).KeepFocus()
					resumeBtn.Children(func() {
						smallText(m.ChatQueueResume(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
					})
					pressable(resumeBtn).OnClick(func() {
						if cfg.CanWrite && !cfg.ResumeBusy {
							cfg.OnResume()
						}
					})
				}
			})

			if cfg.Collapsed {
				return
			}

			hlineColor(p.line)
			ui.ScrollView().Style(
				style.Width(style.Fill),
				style.MaxHeight(sz(chatQueueTrayMaxH)),
			).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(4, 6), style.Gap(2)).Children(func() {
					thumbSz := sz(24)
					for rowIdx, item := range cfg.Items {
						it := item
						pos := rowIdx + 1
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
							if len(it.Thumbs) > 0 {
								ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
									shown := min(len(it.Thumbs), chatQueueMaxVisibleThumbs)
									for ti := range shown {
										imgIdx := ti
										th := it.Thumbs[ti]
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
										).Role(ui.RoleButton).Label(cmp.Or(th.Label, m.ChatLightboxTitle())).KeepFocus()
										tile.Children(func() {
											if th.Bitmap != nil {
												ui.Image(th.Bitmap).Fit(ui.Cover).Style(style.Width(thumbSz), style.Height(thumbSz))
											} else {
												styledIcon(iconImage, fsSmall, p.faint)
											}
										})
										if cfg.OnOpenThumb != nil {
											pressable(tile).OnClick(func() {
												cfg.OnOpenThumb(it.ID, pos, imgIdx)
											})
										}
									}
									if extra := len(it.Thumbs) - shown; extra > 0 {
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
										if cfg.OnOpenThumb != nil {
											pressable(more).OnClick(func() {
												cfg.OnOpenThumb(it.ID, pos, shown)
											})
										}
									}
								})
							}

							if tag := strings.TrimSpace(it.SourceTag); tag != "" {
								ui.Row().Key("chat-queue-src-"+it.ID).Style(
									style.Padding(2, 6),
									style.Radius(rSmall),
									style.Background(p.fill),
									style.Align(style.Center),
									style.NoShrink(true),
								).Children(func() {
									smallText(tag, p.faint, style.SingleLine(true))
								})
							}

							summaryCol := style.Palette.Text
							if it.SummaryMuted {
								summaryCol = style.Palette.TextMuted
							}
							smallText(it.Summary, summaryCol, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))

							showSend := cfg.OnSendNow != nil && !it.HideSendNow
							showEdit := cfg.OnEdit != nil && !it.HideEdit
							showRm := cfg.OnRemove != nil && !it.HideRemove
							if showSend || showEdit || showRm {
								ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
									if showSend {
										sendBtn := chatActionIconButtonWith(t, iconArrowRight, m.ChatQueueSendNow(), p.faint).
											Key("chat-queue-send-" + it.ID).Disabled(!cfg.CanWrite || it.Busy).KeepFocus()
										sendBtn.OnClick(func() {
											if cfg.CanWrite && !it.Busy {
												cfg.OnSendNow(it.ID)
											}
										})
									}
									if showEdit {
										editBtn := chatActionIconButtonWith(t, iconPencil, m.ChatQueueEditRecall(), p.faint).
											Key("chat-queue-edit-" + it.ID).Disabled(!cfg.CanWrite || it.Busy).KeepFocus()
										editBtn.OnClick(func() {
											if cfg.CanWrite && !it.Busy {
												cfg.OnEdit(it.ID)
											}
										})
									}
									if showRm {
										rmBtn := chatActionIconButtonWith(t, iconTrash, m.ChatQueueRemove(), p.faint).
											Key("chat-queue-rm-" + it.ID).Disabled(!cfg.CanWrite || it.Busy).KeepFocus()
										rmBtn.OnClick(func() {
											if cfg.CanWrite && !it.Busy {
												cfg.OnRemove(it.ID)
											}
										})
									}
								})
							}
						})
					}
				})
			})
		})
	})
}

// --- 4. 待发草稿附件条（48×48 图片缩略图 + 非图片文件胶囊）

type chatDraftAttachmentItem struct {
	ID      string
	Path    string
	Name    string
	IsImage bool
	Thumb   *ui.Bitmap
}

type chatDraftImagesStripConfig struct {
	Key        string // 默认 "chat-att-tray"
	ItemPrefix string // 默认 "chat-att"
	Items      []chatDraftAttachmentItem
	Theme      *ui.Theme
	Msg        *locales.Messages
	OnOpen     func(imgIdx int, item chatDraftAttachmentItem)
	OnRemove   func(idx int, item chatDraftAttachmentItem)
}

// chatDraftImagesStrip 渲染输入卡顶部的待发附件条：
// 图片使用 48×48 缩略图，右上常驻小圆删除钮与全覆盖打开热区同级分离，避免误点开大图；非图片以文件胶囊呈现。
func chatDraftImagesStrip(cfg chatDraftImagesStripConfig) {
	if len(cfg.Items) == 0 {
		return
	}
	t, p := chatWidgetPalette(cfg.Theme)
	m := chatWidgetMessages(cfg.Msg)
	trayKey := cmp.Or(cfg.Key, "chat-att-tray")
	prefix := cmp.Or(cfg.ItemPrefix, "chat-att")
	thumbSize := sz(48)
	imgIdx := 0

	ui.Row().Key(trayKey).Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
		for i, item := range cfg.Items {
			idx := i
			att := item
			if att.IsImage {
				curImgIdx := imgIdx
				imgIdx++
				tile := ui.Box().Key(prefix+"-"+att.ID).Style(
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
					// 打开热区与右上角删除钮同级分离，点击删除绝不误开大图预览弹窗；
					// KeepFocus 避免输入区获焦时点击缩略图或删除钮先失焦触发 compSig 重建而吞掉首次点击。
					openHit := ui.Box().Key(prefix+"-open-"+att.ID).Style(
						style.Position(style.Absolute),
						style.Top(0),
						style.Right(0),
						style.Bottom(0),
						style.Left(0),
						style.Align(style.Center),
						style.Justify(style.Center),
					).Role(ui.RoleButton).Label(m.ChatLightboxTitle()).KeepFocus()
					if name := strings.TrimSpace(att.Name); name != "" {
						openHit.Tooltip(name)
					}
					openHit.Children(func() {
						if att.Thumb != nil {
							ui.Image(att.Thumb).Fit(ui.Cover).Style(style.Width(thumbSize), style.Height(thumbSize))
						} else {
							styledIcon(iconImage, iconSize, p.faint)
						}
					})
					if cfg.OnOpen != nil {
						pressable(openHit).OnClick(func() {
							cfg.OnOpen(curImgIdx, att)
						})
					}

					if cfg.OnRemove != nil {
						rm := ui.Row().Key(prefix+"-rm-"+att.ID).Style(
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
						).Role(ui.RoleButton).Label(m.CommonRemove()).KeepFocus()
						rm.Children(func() {
							styledIcon(iconClose, fsSmall, style.Palette.Text)
						})
						pressable(rm).OnClick(func() {
							cfg.OnRemove(idx, att)
						})
					}
				})
				continue
			}

			ui.Row().Key(prefix+"-"+att.ID).Style(
				style.Gap(4),
				style.Padding(2, 4, 2, 8),
				style.Radius(rRow),
				style.Background(p.wash),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Align(style.Center),
			).Children(func() {
				fileGlyphWith(t, cmp.Or(att.Path, att.Name), fsSmall)
				ui.Text(att.Name).Style(style.FontSize(fsSmall), style.MaxLines(1), style.MaxWidth(180)).Tooltip(cmp.Or(att.Path, att.Name))
				if cfg.OnRemove != nil {
					pressable(iconButtonSized(iconClose, m.CommonRemove(), miniBox(), fsSmall)).
						Key(prefix + "-rm-" + att.ID).KeepFocus().OnClick(func() {
						cfg.OnRemove(idx, att)
					})
				}
			})
		}
	})
}

// --- 5. 无状态媒体大图浮层 Chrome（92%×90% 遮罩/面板 + 右上浮条 + 左右翻页 + 底部停靠槽）

func chatMediaOverlayStageSize(winW, winH int) (stageW, stageH float32) {
	w := max(float32(winW), 320)
	h := max(float32(winH), 240)
	return max(float32(math.Round(float64(w*0.92))), 320),
		max(float32(math.Round(float64(h*0.90))), 260)
}

type chatMediaOverlayShellConfig struct {
	OpenSig      *ui.Signal[bool]
	BackdropKey  string
	PanelKey     string
	PanelLabel   string
	PanelLabelFn func() string // 可选：响应式无障碍标题（随语言切换自动更新）
	Shortcuts    func()
	Body         func()
}

// chatMediaOverlayShell 提供近全屏媒体浮层的 DialogBase 遮罩与圆角面板外壳，不持有任何媒体状态机。
func chatMediaOverlayShell(cfg chatMediaOverlayShellConfig) {
	c := ui.Current()
	ui.DialogBase(cfg.OpenSig, func(backdrop, panel ui.Element) {
		if cfg.Shortcuts != nil {
			cfg.Shortcuts()
		}
		backdrop.Key(cmp.Or(cfg.BackdropKey, "chat-media-backdrop")).Style(
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Background(chatOverlayBackdrop),
			style.Padding(24),
		)
		panel.Key(cmp.Or(cfg.PanelKey, "chat-media-panel")).Style(
			style.Radius(rCard),
			style.Overflow(style.Clip),
			style.BorderWidth(hairline),
			style.BorderColor(func() style.Color { return colors(currentTheme(c)).line }),
			style.Background(func() style.Color { return colors(currentTheme(c)).band }),
		)
		if cfg.PanelLabelFn != nil {
			panel.Label(cfg.PanelLabelFn)
		} else if cfg.PanelLabel != "" {
			panel.Label(cfg.PanelLabel)
		}
		elevFloatReactive(panel)
		if cfg.Body != nil {
			panel.Children(cfg.Body)
		}
	})
}

type chatMediaZoomControls struct {
	Percent      int
	ZoomOutKey   string
	ZoomInKey    string
	ZoomResetKey string
	OnZoomOut    func()
	OnZoomIn     func()
	OnZoomReset  func()
}

type chatMediaOverlayNav struct {
	PrevKey   string
	NextKey   string
	PrevLabel string
	NextLabel string
	OnPrev    func()
	OnNext    func()
}

type chatMediaOverlayChromeConfig struct {
	StageKey           string
	StageLabel         string
	HeaderKey          string
	FooterKey          string
	CloseKey           string
	WinW               int
	WinH               int
	Theme              *ui.Theme
	Msg                *locales.Messages
	Zoom               *chatMediaZoomControls
	Nav                *chatMediaOverlayNav
	BindKeyAction      func(id string, fn func()) // 可选：绑定用户自定义快捷键（*app 传 a.bindScopedShortcut，缺省回退默认键位）
	TopRightExtra      func()
	OnClose            func()
	OnStage            func(stage ui.Element)
	Canvas             func(stageW, stageH float32)
	FooterBottomOffset float32
	FooterPill         func()
	FooterDockLeft     func()
	FooterDockCenter   func()
	FooterDockRight    func()
}

// chatMediaOverlayChrome 仅负责无状态 92%×90% 画布 Chrome：右上角缩放/动作/关闭浮条、可选左右翻页浮钮、
// 底部单胶囊元信息条或三栏对称（1fr auto 1fr）多图胶片停靠槽；具体媒体状态机由调用方独立维护。
func chatMediaOverlayChrome(cfg chatMediaOverlayChromeConfig) {
	_, pal := chatWidgetPalette(cfg.Theme)
	msg := chatWidgetMessages(cfg.Msg)
	stageW, stageH := chatMediaOverlayStageSize(cfg.WinW, cfg.WinH)

	if cfg.Zoom != nil {
		bindKey := cfg.BindKeyAction
		if bindKey == nil {
			bindKey = bindKeyActionDefault
		}
		if cfg.Zoom.OnZoomIn != nil {
			bindKey("zoomIn", cfg.Zoom.OnZoomIn)
		}
		if cfg.Zoom.OnZoomOut != nil {
			bindKey("zoomOut", cfg.Zoom.OnZoomOut)
		}
		if cfg.Zoom.OnZoomReset != nil {
			bindKey("zoomReset", cfg.Zoom.OnZoomReset)
		}
	}

	stage := ui.Box().Key(cmp.Or(cfg.StageKey, "chat-media-stage")).Style(
		style.Width(stageW),
		style.Height(stageH),
		style.Background(pal.band),
		style.Overflow(style.Clip),
	)
	if cfg.StageLabel != "" {
		stage.Label(cfg.StageLabel)
	}
	if cfg.OnStage != nil {
		cfg.OnStage(stage)
	}

	stage.Children(func() {
		if cfg.Canvas != nil {
			cfg.Canvas(stageW, stageH)
		}

		// 右上角缩放、扩展动作与关闭浮条
		hdr := ui.Row().Style(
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
		)
		if cfg.HeaderKey != "" {
			hdr.Key(cfg.HeaderKey)
		}
		hdr.Children(func() {
			if z := cfg.Zoom; z != nil {
				outBtn := pressable(iconButtonSized(iconZoomOut, msg.ImagesZoomOut(), compactBox(), smallIcon())).
					Key(cmp.Or(z.ZoomOutKey, "chat-media-zoom-out"))
				if z.OnZoomOut != nil {
					outBtn.OnClick(z.OnZoomOut)
				}
				pct := max(z.Percent, 1)
				ui.Text(fmt.Sprintf("%d%%", pct)).Style(
					style.MinWidth(42),
					style.TextAlign(style.Center),
					style.FontSize(fsSmall),
					style.FontFeatures("tnum"),
					style.TextColor(style.Palette.TextMuted),
				)
				inBtn := pressable(iconButtonSized(iconZoomIn, msg.ImagesZoomIn(), compactBox(), smallIcon())).
					Key(cmp.Or(z.ZoomInKey, "chat-media-zoom-in"))
				if z.OnZoomIn != nil {
					inBtn.OnClick(z.OnZoomIn)
				}
				resetBtn := pressable(iconButtonSized(iconRefresh, msg.ImagesZoomReset(), compactBox(), smallIcon())).
					Key(cmp.Or(z.ZoomResetKey, "chat-media-zoom-reset"))
				if z.OnZoomReset != nil {
					resetBtn.OnClick(z.OnZoomReset)
				}
				ui.Box().Style(style.Width(hairline), style.Height(14), style.Margin(0, 4), style.Background(pal.line))
			}
			if cfg.TopRightExtra != nil {
				cfg.TopRightExtra()
			}
			closeBtn := pressable(iconButtonSized(iconClose, msg.CommonClose(), compactBox(), smallIcon())).
				Key(cmp.Or(cfg.CloseKey, "chat-media-close"))
			if cfg.OnClose != nil {
				closeBtn.OnClick(cfg.OnClose)
			}
		})

		// 左右翻页浮钮（仅多图场景渲染）
		if nav := cfg.Nav; nav != nil {
			renderNav := func(key string, ic *ui.SVG, label string, leftSide bool, onClick func()) {
				szBtn := sz(34)
				btn := ui.Row().Key(key).Style(
					style.Position(style.Absolute),
					style.Top((stageH-szBtn)/2),
					style.Width(szBtn),
					style.Height(szBtn),
					style.Radius(full(szBtn)),
					style.Background(chatTranslucentCard(pal)),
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
				if onClick != nil {
					pressable(btn).OnClick(onClick)
				}
			}
			renderNav(cmp.Or(nav.PrevKey, "chat-media-prev"), iconChevronLeft, cmp.Or(nav.PrevLabel, msg.ChatLightboxPrev()), true, nav.OnPrev)
			renderNav(cmp.Or(nav.NextKey, "chat-media-next"), iconChevron, cmp.Or(nav.NextLabel, msg.ChatLightboxNext()), false, nav.OnNext)
		}

		// 底部停靠槽：支持三栏对称多图胶片坞或左下悬浮元信息胶囊
		switch {
		case cfg.FooterDockLeft != nil || cfg.FooterDockCenter != nil || cfg.FooterDockRight != nil:
			foot := ui.Box().Style(
				style.Position(style.Absolute),
				style.Bottom(14),
				style.Left(16),
				style.Right(16),
				style.Columns(style.Tracks(style.Fr(1), style.FitContent(), style.Fr(1))),
				style.Gap(12),
				style.Align(style.Center),
			)
			if cfg.FooterKey != "" {
				foot.Key(cfg.FooterKey)
			}
			foot.Children(func() {
				ui.Row().Style(style.MinWidth(0), style.Justify(style.Start), style.Align(style.Center)).Children(func() {
					if cfg.FooterDockLeft != nil {
						cfg.FooterDockLeft()
					}
				})
				ui.Row().Style(style.Justify(style.Center), style.Align(style.Center)).Children(func() {
					if cfg.FooterDockCenter != nil {
						cfg.FooterDockCenter()
					}
				})
				ui.Row().Style(style.MinWidth(0), style.Justify(style.End), style.Align(style.Center)).Children(func() {
					if cfg.FooterDockRight != nil {
						cfg.FooterDockRight()
					}
				})
			})
		case cfg.FooterPill != nil:
			bottomOff := cfg.FooterBottomOffset
			if bottomOff <= 0 {
				bottomOff = 12
			}
			pill := ui.Row().Style(
				style.Position(style.Absolute),
				style.Bottom(bottomOff),
				style.Left(14),
				style.MaxWidth(max(stageW-28, 160)),
				style.Padding(4, 12),
				style.Gap(8),
				style.Radius(rPill),
				style.Align(style.Center),
				style.Background(pal.card),
				style.BorderWidth(hairline),
				style.BorderColor(pal.line),
			)
			if cfg.FooterKey != "" {
				pill.Key(cfg.FooterKey)
			}
			pill.Children(cfg.FooterPill)
		}
	})
}

// --- 6. 底部停靠垂直编号权限审批卡

func chatPermOptionsFrom(m locales.Messages, allowRoundEligible bool, ruleLabel string) []chatPermOption {
	opts := []chatPermOption{{
		Behavior: "allow",
		Label:    m.ChatPermAllow(),
		Detail:   m.ChatPermAllowDetail(),
		Kind:     "accent",
	}}
	if allowRoundEligible {
		opts = append(opts, chatPermOption{
			Behavior: "allow_round",
			Label:    m.ChatPermAllowRound(),
			Detail:   m.ChatPermAllowRoundDetail(),
			Kind:     "neutral",
		})
	}
	if ruleLabel != "" {
		opts = append(opts, chatPermOption{
			Behavior: "allow_session",
			Label:    m.DiscPermAllowSession(),
			Detail:   m.ChatPermAllowSessionDetail(ruleLabel),
			Tip:      ruleLabel,
			Kind:     "neutral",
		})
	}
	opts = append(opts, chatPermOption{
		Behavior: "deny",
		Label:    m.ChatPermDeny(),
		Detail:   m.ChatPermDenyDetail(),
		Kind:     "danger",
	})
	return opts
}

type chatPermissionItem struct {
	ID                 string
	Tool               string
	Summary            string
	FullCommand        string
	Workspace          string
	BlockedSegments    []string
	RuleLabel          string
	AllowRoundEligible bool
	Busy               bool
	Error              string
	Expanded           bool
}

type chatPermissionDockConfig struct {
	Items             []chatPermissionItem
	Feedback          string
	CanWrite          bool
	PrimaryFocusIdx   int
	ScrollFocusedInto bool
	OnFocusScrolled   func()
	CopiedSig         *ui.Signal[string]
	MaxWidth          float32 // >0 时按居中版心约束
	Theme             *ui.Theme
	Msg               *locales.Messages
	OnDismissFeedback func()
	OnPeekTerminal    func(permID string)
	OnToggleFold      func(permID string, nextExpanded bool)
	OnCopyCommand     func(permID, copyKey, cmd string)
	OnDecide          func(permID, behavior string)
}

// chatPermissionDock 渲染底部停靠的垂直编号权限审批卡栈与他端已裁决回显条。
func chatPermissionDock(cfg chatPermissionDockConfig) {
	if len(cfg.Items) == 0 && cfg.Feedback == "" {
		return
	}
	t, p := chatWidgetPalette(cfg.Theme)
	m := chatWidgetMessages(cfg.Msg)

	chatCenteredColumn(cfg.MaxWidth, func() {
		ui.Column().Key("chat-perm-stack").Style(style.Gap(8)).Children(func() {
			if cfg.Feedback != "" {
				ui.Row().Key("chat-perm-feedback").Style(
					style.Padding(6, 12),
					style.Gap(8),
					style.Radius(rCard),
					style.Background(p.raised),
					style.BorderWidth(hairline),
					style.BorderColor(p.line),
					style.Align(style.Center),
				).Children(func() {
					styledIcon(iconCheck, fsSmall, p.sage)
					smallText(cfg.Feedback, style.Palette.TextMuted, style.Grow(1), style.Shrink(1), style.MinWidth(0))
					if cfg.OnDismissFeedback != nil {
						pressable(iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall)).OnClick(cfg.OnDismissFeedback)
					}
				})
			}
			if len(cfg.Items) == 0 {
				return
			}
			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				for idx, item := range cfg.Items {
					perm := item
					isPrimary := idx == 0
					rawCmd := cmp.Or(strings.TrimSpace(perm.FullCommand), strings.TrimSpace(perm.Summary))
					hasFull := perm.FullCommand != "" && perm.FullCommand != perm.Summary
					shownCmd, foldedLines := foldChatCommandLines(rawCmd, perm.Expanded)
					if !perm.Expanded && hasFull && strings.TrimSpace(perm.Summary) != "" && foldedLines == 0 {
						shownCmd = strings.TrimSpace(perm.Summary)
					}
					canFold := hasFull || foldedLines > 0
					opts := chatPermOptionsFrom(m, perm.AllowRoundEligible, perm.RuleLabel)
					focusIdx := -1
					if isPrimary && cfg.PrimaryFocusIdx >= 0 && cfg.PrimaryFocusIdx < len(opts) {
						focusIdx = cfg.PrimaryFocusIdx
					}

					card := ui.Column().Key("chat-perm-"+perm.ID).Style(
						style.Width(style.Fill),
						style.Padding(8, 8, 6, 8),
						style.Gap(6),
					)
					chatPromptBannerSurfaceWith(card, t)
					card.Children(func() {
						// 顶栏：柔和琥珀色工具标题 + 工作目录 + 右上角终端速览与快速拒绝轻图标
						ui.Row().Style(style.Width(style.Fill), style.Padding(0, 4), style.Gap(8), style.Align(style.Start)).Children(func() {
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
									styledIcon(iconHexAlert, fsSmall, p.honey)
									smallText(m.ChatPermTitle(cmp.Or(perm.Tool, "Tool")), p.honey, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
								})
								if ws := strings.TrimSpace(perm.Workspace); ws != "" {
									ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
										styledIcon(iconFolder, fsSmall, p.faint)
										smallText(ws, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(ws)
									})
								}
							})
							ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								if cfg.OnPeekTerminal != nil {
									chatActionIconButtonWith(t, iconTerminal, m.ChatPeekTerminal(), p.faint).Key("chat-perm-peek-" + perm.ID).OnClick(func() {
										cfg.OnPeekTerminal(perm.ID)
									})
								}
								if cfg.CanWrite && !perm.Busy && cfg.OnDecide != nil {
									chatActionIconButtonWith(t, iconClose, m.ChatPermDeny(), p.faint).Key("chat-perm-dismiss-" + perm.ID).Style(
										style.Hover(style.TextColor(style.Palette.Danger), style.Background(soft(t, style.Palette.Danger))),
									).OnClick(func() {
										cfg.OnDecide(perm.ID, "deny")
									})
								}
							})
						})

						// 命令预览区：可折叠带复制等宽代码盒
						if shownCmd != "" {
							copyKey := "perm:" + perm.ID
							ui.Row().Style(
								style.Width(style.Fill),
								style.Padding(8, 12),
								style.Gap(8),
								style.Radius(rControl),
								style.Background(p.code),
								style.BorderWidth(hairline),
								style.BorderColor(p.line),
								style.Align(style.Start),
							).Children(func() {
								ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
									renderCmd := func() {
										cmdText := ui.Text(shownCmd).Style(
											style.FontSize(fsSmall),
											style.Font(monoFont),
											style.TextColor(style.Palette.Text),
											style.LineHeight(1.45),
										).Selectable()
										if !perm.Expanded {
											cmdText.Style(style.MaxLines(chatPermCmdFoldLines))
										}
									}
									if perm.Expanded {
										ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(sz(180))).Children(renderCmd)
									} else {
										renderCmd()
									}
									if foldedLines > 0 {
										smallText(m.ChatDiffMoreLines(foldedLines), p.faint, style.Font(monoFont), style.FontFeatures("tnum"))
									}
									if canFold && cfg.OnToggleFold != nil {
										lbl := m.ChatPermShowCommand()
										if perm.Expanded {
											lbl = m.ChatPermHideCommand()
										}
										foldBtn := ui.Row().Key("chat-perm-fold-"+perm.ID).Style(
											style.AlignSelf(style.Start),
											style.Padding(2, 4),
											style.Radius(rSmall),
											style.Hover(style.Background(p.wash)),
											hoverColorTransition,
										).Role(ui.RoleButton).Label(lbl)
										foldBtn.Children(func() {
											smallText(lbl, style.Palette.TextMuted)
										})
										pressable(foldBtn).OnClick(func() {
											cfg.OnToggleFold(perm.ID, !perm.Expanded)
										})
									}
								})
								if cfg.OnCopyCommand != nil {
									if cfg.CopiedSig != nil {
										ui.DynamicOn(func() bool {
											return cfg.CopiedSig.Get() == copyKey
										}, func(copied bool) {
											ic, col, tip := iconCopy, p.faint, m.ChatActionCopy()
											if copied {
												ic, col, tip = iconCheck, p.sage, m.ChatActionCopied()
											}
											chatActionIconButtonWith(t, ic, tip, col).Key("chat-perm-copy-" + perm.ID).OnClick(func() {
												cfg.OnCopyCommand(perm.ID, copyKey, rawCmd)
											})
										})
									} else {
										chatActionIconButtonWith(t, iconCopy, m.ChatActionCopy(), p.faint).Key("chat-perm-copy-" + perm.ID).OnClick(func() {
											cfg.OnCopyCommand(perm.ID, copyKey, rawCmd)
										})
									}
								}
							})
						}

						if len(perm.BlockedSegments) > 0 {
							smallText(m.ChatPermBlockedWarning(strings.Join(perm.BlockedSegments, ", ")), style.Palette.TextMuted, style.Padding(0, 4), style.LineHeight(1.35))
						}
						if !cfg.CanWrite {
							smallText(m.ChatComposerReadOnly(), p.honey, style.Padding(0, 4), style.LineHeight(1.35))
						}
						if perm.Error != "" {
							smallText(perm.Error, style.Palette.Danger, style.Padding(0, 4), style.LineHeight(1.35))
						}

						// 纵向全宽编号选项列表（1–4）
						ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
							for oi, opt := range opts {
								behavior := opt.Behavior
								num := ""
								if isPrimary && oi < 4 {
									num = strconv.Itoa(oi + 1)
								}
								row := chatPermOptionRowWith(t, num, opt.Label, opt.Detail, opt.Tip, oi == focusIdx, opt.Kind == "danger", !cfg.CanWrite || perm.Busy)
								row.Key("chat-perm-" + behavior + "-" + perm.ID).OnClick(func() {
									if cfg.CanWrite && !perm.Busy && cfg.OnDecide != nil {
										cfg.OnDecide(perm.ID, behavior)
									}
								})
								if isPrimary && oi == focusIdx && cfg.ScrollFocusedInto {
									if cfg.OnFocusScrolled != nil {
										cfg.OnFocusScrolled()
									}
									row.ScrollIntoView(ui.ScrollIntoViewOptions{})
								}
							}
						})

						if isPrimary && cfg.CanWrite && !perm.Busy {
							smallText(m.ChatPermKeyHint(min(len(opts), 4)), p.faint, style.Padding(0, 8))
						}
					})
				}
			})
		})
	})
}

// --- 7. 可折叠 Todo 条与多级派发树后台任务条（共用引擎级 ui.Transition 平滑进出场）

type chatTodoBarSnapshot struct {
	Visible      bool
	Sig          uint64
	Items        []history.TodoItem
	Collapsed    bool
	Working      bool
	MaxWidth     float32
	Theme        *ui.Theme
	Locale       string
	ReduceMotion bool
	Msg          *locales.Messages
	OnToggle     func()
	OnDismiss    func()
}

type chatTodoBarConfig struct {
	SlotKey      string // 默认 "chat-todo-bar-slot"
	Read         func() chatTodoBarSnapshot
	Items        []history.TodoItem
	Collapsed    bool
	Working      bool
	MaxWidth     float32 // >0 时按居中版心约束并带 24pt 水平留白
	Theme        *ui.Theme
	ReduceMotion bool
	Msg          *locales.Messages
	Chevron      func(key string, open bool, size float32, col style.Color) ui.Element
	OnToggle     func()
	OnDismiss    func()
}

func renderChatTodoBarHeader(s chatTodoBarSnapshot, chevron func(key string, open bool, size float32, col style.Color) ui.Element) {
	if len(s.Items) == 0 {
		return
	}
	t, p := chatWidgetPalette(s.Theme)
	m := chatWidgetMessages(s.Msg)
	done := 0
	activeText := ""
	activeInProgress := false
	for _, it := range s.Items {
		if it.Status == "completed" {
			done++
		} else if it.Status == "in_progress" && activeText == "" {
			activeInProgress = true
			activeText = cmp.Or(strings.TrimSpace(it.ActiveForm), strings.TrimSpace(it.Content))
		}
	}
	allDone := done == len(s.Items)
	summary := activeText
	if summary == "" {
		if allDone {
			summary = m.ChatTodoAllDone()
		} else {
			summary = strings.TrimSpace(s.Items[0].Content)
		}
	}

	ui.Row().Key("chat-todo-head-wrap").Style(style.Padding(4, 6), style.Gap(4), style.Align(style.Center)).Children(func() {
		head := ui.Row().Key("chat-todo-header").Style(
			style.Grow(1),
			style.Shrink(1),
			style.MinWidth(0),
			style.Gap(8),
			style.Align(style.Center),
			style.Padding(4, 6),
			style.Radius(rRow),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
		).Role(ui.RoleButton).Label(m.ChatTodoProgress(done, len(s.Items)))
		head.Children(func() {
			switch {
			case allDone:
				styledIcon(iconCheck, fsSmall, p.sage)
			case s.Collapsed && s.Working && activeInProgress:
				hexSpinnerWith(s.ReduceMotion, fsSmall, style.Palette.Accent, summary)
			default:
				styledIcon(iconTasks, fsSmall, p.faint)
			}
			txtCol := style.Palette.Text
			fw := fwMedium
			if allDone {
				txtCol = style.Palette.TextMuted
				fw = fwBody
			}
			smallText(summary, txtCol, style.FontWeight(style.Weight(fw)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			pillBg, pillFg := p.wash, style.Palette.TextMuted
			if allDone {
				pillBg, pillFg = soft(t, p.sage), p.sage
			}
			ui.Row().Style(
				style.Padding(2, 6),
				style.Radius(full(sz(18))),
				style.Background(pillBg),
				style.Align(style.Center),
				style.NoShrink(true),
			).Children(func() {
				smallText(fmt.Sprintf("%d/%d", done, len(s.Items)), pillFg, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
			})
			chatWidgetChevron(chevron, "chat-todo-chev", !s.Collapsed, fsSmall, p.faint)
		})
		if s.OnToggle != nil {
			head.OnClick(s.OnToggle)
		}

		if s.OnDismiss != nil {
			pressable(iconButtonSized(iconClose, m.ChatTodoDismiss(), compactBox(), fsSmall)).Key("chat-todo-dismiss").OnClick(s.OnDismiss)
		}
	})
}

func renderChatTodoBarList(s chatTodoBarSnapshot) {
	if len(s.Items) == 0 {
		return
	}
	_, p := chatWidgetPalette(s.Theme)
	hlineColor(p.line)
	ui.ScrollView().Style(style.MaxHeight(200)).Children(func() {
		ui.Column().Style(style.Gap(2), style.Padding(6, 8)).Children(func() {
			for i, it := range s.Items {
				rowCol := style.Palette.TextMuted
				weight := style.Weight(fwBody)
				rowBg := style.Transparent
				ic := iconHexOutline
				icCol := p.faint
				switch it.Status {
				case "completed":
					ic, icCol = iconCheck, p.sage
				case "in_progress":
					ic, icCol = iconSparkles, style.Palette.Accent
					rowCol = style.Palette.Text
					weight = style.Weight(fwMedium)
					rowBg = p.wash
				}
				ui.Row().Key("chat-todo-item-"+strconv.Itoa(i)).Style(
					style.Gap(8),
					style.Padding(4, 6),
					style.Radius(rRow),
					style.Background(rowBg),
					style.Align(style.Center),
				).Children(func() {
					if it.Status == "in_progress" && s.Working {
						hexSpinnerWith(s.ReduceMotion, fsSmall, style.Palette.Accent, it.Content)
					} else {
						styledIcon(ic, fsSmall, icCol)
					}
					smallText(strings.TrimSpace(it.Content), rowCol, style.FontWeight(weight), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				})
			}
		})
	})
}

// chatTodoBarView 渲染带平滑进出场与展开折叠过渡的任务清单底栏。
// 当提供 cfg.Read 时在原语内部将「整栏存在性门控」与「顶栏/展开列表刷新」拆为两层：
// 可见期间外层 slot 原地保活不触发 240ms 双栏重影，折叠态切换触发内层 chatTodoListMotion 真实平滑折叠动画。
func chatTodoBarView(cfg chatTodoBarConfig) {
	slotKey := cmp.Or(cfg.SlotKey, "chat-todo-bar-slot")
	if cfg.Read != nil {
		c := ui.Current()
		// 单次响应式周期只求值一次 cfg.Read，消除 7 个子块重复加锁、过滤与 FNV 哈希。
		snapMemo := ui.NewMemoFunc(cfg.Read, func(a, b chatTodoBarSnapshot) bool {
			return !a.Visible && !b.Visible
		})
		read := snapMemo.Get
		ui.Show(func() bool {
			return read().Visible
		}, func() {
			slot := ui.Box().Key(slotKey).Style(
				style.Width(style.Fill),
				style.Align(style.Center),
				style.NoShrink(true),
				style.Overflow(style.Clip),
				style.Dynamic(func() style.Attr {
					if read().MaxWidth > 0 {
						return style.Padding(0, 24)
					}
					return style.Padding(0)
				}),
				ui.Animate(chatTodoBarMotion),
				style.Enter(style.Of(style.Opacity(0), style.Translate(0, 4))),
				style.Exit(style.Of(style.Collapse(true), style.Opacity(0), style.Translate(0, -6))),
			)
			slot.Children(func() {
				inner := ui.Column().Style(
					style.Width(style.Fill),
					style.MinWidth(0),
					style.Dynamic(func() style.Attr {
						if mw := read().MaxWidth; mw > 0 {
							return style.MaxWidth(mw)
						}
						return style.Of()
					}),
				)
				inner.Children(func() {
					box := ui.Column().Key("chat-todo-bar").Style(
						style.Dynamic(func() style.Attr {
							th := read().Theme
							if th == nil {
								th = currentTheme(c)
							}
							p := colors(th)
							return style.Of(
								style.Background(p.raised),
								style.BorderWidth(hairline),
								style.BorderColor(p.line),
							)
						}),
						style.Radius(rCard),
						style.Overflow(style.Clip),
					)
					elevCard(box)
					box.Children(func() {
						type headKey struct {
							sig       uint64
							collapsed bool
							working   bool
							rm        bool
							theme     *ui.Theme
							locale    string
						}
						var lastHK headKey
						var headSnap chatTodoBarSnapshot
						ui.DynamicOn(func() headKey {
							s := read()
							if !s.Visible {
								// 退场动画期间保持最后可见快照不清空，避免 240ms 退场过程变空白。
								return lastHK
							}
							headSnap = s
							lastHK = headKey{
								sig:       s.Sig,
								collapsed: s.Collapsed,
								working:   s.Working,
								rm:        s.ReduceMotion,
								theme:     s.Theme,
								locale:    s.Locale,
							}
							return lastHK
						}, func(_ headKey) {
							if !headSnap.Visible {
								return
							}
							renderChatTodoBarHeader(headSnap, cfg.Chevron)
						})

						ui.Show(func() bool {
							s := read()
							return s.Visible && !s.Collapsed
						}, func() {
							listWrap := ui.Column().Key("chat-todo-list").Style(
								style.Width(style.Fill),
								style.Overflow(style.Clip),
								ui.Animate(chatTodoListMotion),
								style.Enter(style.Of(style.Opacity(0), style.Translate(0, -2))),
								style.Exit(style.Of(style.Collapse(true), style.Opacity(0))),
							)
							listWrap.Children(func() {
								type listKey struct {
									sig     uint64
									working bool
									rm      bool
									theme   *ui.Theme
									locale  string
								}
								var lastLK listKey
								var listSnap chatTodoBarSnapshot
								ui.DynamicOn(func() listKey {
									s := read()
									if !s.Visible || s.Collapsed {
										return lastLK
									}
									listSnap = s
									lastLK = listKey{
										sig:     s.Sig,
										working: s.Working,
										rm:      s.ReduceMotion,
										theme:   s.Theme,
										locale:  s.Locale,
									}
									return lastLK
								}, func(_ listKey) {
									if !listSnap.Visible {
										return
									}
									renderChatTodoBarList(listSnap)
								})
							})
						})
					})
				})
			})
		})
		return
	}

	if len(cfg.Items) == 0 {
		return
	}
	_, p := chatWidgetPalette(cfg.Theme)
	snap := chatTodoBarSnapshot{
		Visible:      true,
		Items:        cfg.Items,
		Collapsed:    cfg.Collapsed,
		Working:      cfg.Working,
		MaxWidth:     cfg.MaxWidth,
		Theme:        cfg.Theme,
		ReduceMotion: cfg.ReduceMotion,
		Msg:          cfg.Msg,
		OnToggle:     cfg.OnToggle,
		OnDismiss:    cfg.OnDismiss,
	}
	slot := ui.Box().Key(slotKey).Style(
		style.Width(style.Fill),
		style.Align(style.Center),
		style.NoShrink(true),
		style.Overflow(style.Clip),
		ui.Animate(chatTodoBarMotion),
		style.Enter(style.Of(style.Opacity(0), style.Translate(0, 4))),
		style.Exit(style.Of(style.Collapse(true), style.Opacity(0), style.Translate(0, -6))),
	)
	if cfg.MaxWidth > 0 {
		slot.Style(style.Padding(0, 24))
	}
	slot.Children(func() {
		inner := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0))
		if cfg.MaxWidth > 0 {
			inner.Style(style.MaxWidth(cfg.MaxWidth))
		}
		inner.Children(func() {
			box := ui.Column().Key("chat-todo-bar").Style(
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Radius(rCard),
				style.Overflow(style.Clip),
			)
			elevCard(box)
			box.Children(func() {
				renderChatTodoBarHeader(snap, cfg.Chevron)
				if !cfg.Collapsed {
					ui.Column().Key("chat-todo-list").Style(
						style.Width(style.Fill),
						style.Overflow(style.Clip),
						ui.Animate(chatTodoListMotion),
						style.Enter(style.Of(style.Opacity(0), style.Translate(0, -2))),
						style.Exit(style.Of(style.Collapse(true), style.Opacity(0))),
					).Children(func() {
						renderChatTodoBarList(snap)
					})
				}
			})
		})
	})
}

// chatTaskItemView 是后台任务条与多级派发树共用的独立视图模型，与 rpc.SessionChatTask 解耦，
// 提前支持 Depth 多级缩进，不依赖后端协议同步变更。
type chatTaskItemView struct {
	ID          string
	Kind        string
	Status      string
	Depth       int
	Command     string
	Description string
	TerminalID  string
	StartedAtMs int64
	EndedAtMs   int64
	ExitCode    *int
}

// chatTaskRetainEnded 报告非运行中任务是否应在结束后的单行完成胶囊中保留展示：
// 仅保留近期（10 分钟内）已结束的派发 worker（Kind == "worker"）或失败任务（Status == "failed"）；
// 普通 shell/daemon/cron 任务结束后直接退场，避免残留噪声。
func chatTaskRetainEnded(it chatTaskItemView, now time.Time) bool {
	if it.Status == "running" {
		return true
	}
	if it.Kind != "worker" && it.Status != "failed" {
		return false
	}
	if it.EndedAtMs > 0 && !now.IsZero() {
		if now.Sub(time.UnixMilli(it.EndedAtMs)) > chatTaskEndedRetainTTL {
			return false
		}
	}
	return true
}

// chatFilterVisibleTasks 筛出应在后台任务条展示的任务集合：全部运行中任务 + 近期已结束派发 worker/失败任务。
func chatFilterVisibleTasks(items []chatTaskItemView, now time.Time) []chatTaskItemView {
	if len(items) == 0 {
		return nil
	}
	out := make([]chatTaskItemView, 0, len(items))
	for _, it := range items {
		if chatTaskRetainEnded(it, now) {
			out = append(out, it)
		}
	}
	return out
}

// chatTaskItemsFingerprint 计算可见任务列表的稳定签名；无运行中任务且无保留的已结束 worker/失败任务时返回 0。
func chatTaskItemsFingerprint(runningCount int, visible []chatTaskItemView) uint64 {
	if runningCount <= 0 && len(visible) == 0 {
		return 0
	}
	h := fnv.New64a()
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(max(runningCount, 0)))
	_, _ = h.Write(buf[:])
	for _, it := range visible {
		_, _ = h.Write([]byte(it.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Kind))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Status))
		_, _ = h.Write([]byte{0})
		binary.LittleEndian.PutUint64(buf[:], uint64(it.Depth))
		_, _ = h.Write(buf[:])
		_, _ = h.Write([]byte(it.Command))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Description))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.TerminalID))
		binary.LittleEndian.PutUint64(buf[:], uint64(it.StartedAtMs))
		_, _ = h.Write(buf[:])
		binary.LittleEndian.PutUint64(buf[:], uint64(it.EndedAtMs))
		_, _ = h.Write(buf[:])
		if it.ExitCode != nil {
			_, _ = h.Write([]byte{1})
			binary.LittleEndian.PutUint64(buf[:], uint64(*it.ExitCode))
			_, _ = h.Write(buf[:])
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	return h.Sum64()
}

func chatTaskItemStatusLabel(m locales.Messages, it chatTaskItemView) string {
	switch it.Status {
	case "running":
		return m.ChatTaskStatusRunning()
	case "failed":
		if it.ExitCode != nil {
			return m.ChatTaskStatusExitCode(*it.ExitCode)
		}
		return m.ChatTaskStatusFailed()
	case "stopped":
		return m.ChatTaskStatusStopped()
	default:
		return m.ChatTaskStatusCompleted()
	}
}

type chatTasksBarSnapshot struct {
	Visible        bool
	Sig            uint64
	RunningCount   int
	VisibleItems   []chatTaskItemView // 已按 10 分钟留存策略过滤的可见项
	Collapsed      bool
	MaxWidth       float32
	Theme          *ui.Theme
	Locale         string
	Msg            *locales.Messages
	OnToggle       func()
	OnOpenTerminal func()
	OnDismiss      func()
	OnClickItem    func(item chatTaskItemView)
}

type chatTasksBarConfig struct {
	SlotKey        string // 默认 "chat-tasks-bar-slot"
	Read           func() chatTasksBarSnapshot
	RunningCount   int
	Items          []chatTaskItemView
	Now            time.Time // 非零时按 10 分钟窗口过滤已结束项
	Collapsed      bool
	MaxWidth       float32 // >0 时按居中版心约束并带 24pt 水平留白
	Theme          *ui.Theme
	Msg            *locales.Messages
	Chevron        func(key string, open bool, size float32, col style.Color) ui.Element
	OnToggle       func()
	OnOpenTerminal func()
	OnDismiss      func()
	OnClickItem    func(item chatTaskItemView)
}

func renderChatTasksBarHeader(s chatTasksBarSnapshot, chevron func(key string, open bool, size float32, col style.Color) ui.Element) {
	visible := s.VisibleItems
	if s.RunningCount <= 0 && len(visible) == 0 {
		return
	}
	t, p := chatWidgetPalette(s.Theme)
	m := chatWidgetMessages(s.Msg)

	firstRunningCmd := ""
	firstEndedCmd := ""
	hasFailed := false
	for _, it := range visible {
		cmd := oneLine(cmp.Or(it.Command, it.Description, it.ID))
		if it.Status == "running" {
			if firstRunningCmd == "" {
				firstRunningCmd = cmd
			}
			continue
		}
		if it.Status == "failed" {
			hasFailed = true
			if firstEndedCmd == "" {
				firstEndedCmd = cmd
			}
		} else if firstEndedCmd == "" {
			firstEndedCmd = cmd
		}
	}

	allEnded := s.RunningCount <= 0
	var summary, pillText string
	var pillBg, pillFg style.Color
	if allEnded {
		summary = m.ChatTasksAllEnded(len(visible))
		if firstEndedCmd != "" {
			summary += " · " + firstEndedCmd
		}
		pillText = m.ChatTasksEndedBadge(len(visible))
		if hasFailed {
			pillBg, pillFg = soft(t, style.Palette.Danger), style.Palette.Danger
		} else {
			pillBg, pillFg = p.wash, style.Palette.TextMuted
		}
	} else {
		summary = m.ChatTasksRunningSummary(s.RunningCount)
		if firstRunningCmd != "" {
			summary += " · " + firstRunningCmd
		}
		pillText = m.ChatTasksRunningBadge(s.RunningCount)
		pillBg, pillFg = soft(t, p.sage), p.sage
	}

	ui.Row().Key("chat-tasks-head-wrap").Style(style.Padding(4, 6), style.Gap(4), style.Align(style.Center)).Children(func() {
		head := ui.Row().Key("chat-tasks-header").Style(
			style.Grow(1),
			style.Shrink(1),
			style.MinWidth(0),
			style.Gap(8),
			style.Align(style.Center),
			style.Padding(4, 6),
			style.Radius(rRow),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
		).Role(ui.RoleButton).Label(summary).Tooltip(summary)
		head.Children(func() {
			switch {
			case !allEnded:
				ui.Box().Style(
					style.Width(sz(7)),
					style.Height(sz(7)),
					style.Radius(full(sz(7))),
					style.Background(p.sage),
					style.NoShrink(true),
				)
			case hasFailed:
				styledIcon(iconHexAlert, fsSmall, style.Palette.Danger)
			default:
				styledIcon(iconCheck, fsSmall, p.sage)
			}
			txtCol := style.Palette.Text
			fw := fwMedium
			if allEnded && !hasFailed {
				txtCol = style.Palette.TextMuted
				fw = fwBody
			}
			smallText(summary, txtCol, style.FontWeight(style.Weight(fw)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			ui.Row().Style(
				style.Padding(2, 6),
				style.Radius(full(sz(18))),
				style.Background(pillBg),
				style.Align(style.Center),
				style.NoShrink(true),
			).Children(func() {
				smallText(pillText, pillFg, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
			})
			chatWidgetChevron(chevron, "chat-tasks-chev", !s.Collapsed, fsSmall, p.faint)
		})
		if s.OnToggle != nil {
			head.OnClick(s.OnToggle)
		}

		if s.OnOpenTerminal != nil {
			pressable(iconButtonSized(iconTerminal, m.ChatTasksOpenInTerminal(), compactBox(), fsSmall)).Key("chat-tasks-terminal").OnClick(s.OnOpenTerminal)
		}
		if s.OnDismiss != nil {
			pressable(iconButtonSized(iconClose, m.ChatTasksDismiss(), compactBox(), fsSmall)).Key("chat-tasks-dismiss").OnClick(s.OnDismiss)
		}
	})
}

func renderChatTasksBarList(s chatTasksBarSnapshot) {
	visible := s.VisibleItems
	if s.RunningCount <= 0 && len(visible) == 0 {
		return
	}
	t, p := chatWidgetPalette(s.Theme)
	m := chatWidgetMessages(s.Msg)
	visibleRunning := 0
	for _, it := range visible {
		if it.Status == "running" {
			visibleRunning++
		}
	}

	hlineColor(p.line)
	ui.ScrollView().Style(style.MaxHeight(sz(220))).Children(func() {
		ui.Column().Style(style.Gap(2), style.Padding(6, 8)).Children(func() {
			for i, item := range visible {
				it := item
				cmd := oneLine(cmp.Or(it.Command, it.Description, it.ID))
				tip := strings.TrimSpace(cmp.Or(it.Command, it.Description, it.ID))
				dotCol := p.sage
				statusCol := p.sage
				rowTxtCol := style.Palette.Text
				switch it.Status {
				case "running":
				case "failed":
					dotCol = style.Palette.Danger
					statusCol = style.Palette.Danger
				case "stopped":
					dotCol = p.faint
					statusCol = p.faint
					rowTxtCol = style.Palette.TextMuted
				default:
					dotCol = chatTaskEndedDotColor(p)
					statusCol = p.faint
					rowTxtCol = style.Palette.TextMuted
				}
				tagBg, tagFg := p.wash, style.Palette.TextMuted
				switch it.Kind {
				case "daemon":
					tagBg, tagFg = soft(t, p.sky), p.sky
				case "cron":
					tagBg, tagFg = soft(t, p.honey), p.honey
				case "subagent", "worker":
					tagBg, tagFg = soft(t, style.Palette.Accent), style.Palette.Accent
				}

				depth := min(max(it.Depth, 0), 6)
				indent := float32(depth) * 12
				ui.Box().Key("chat-task-wrap-"+strconv.Itoa(i)).Style(
					style.Width(style.Fill),
					style.Padding(0, 0, 0, indent),
				).Children(func() {
					row := ui.Row().Key("chat-task-item-"+strconv.Itoa(i)).Style(
						style.Width(style.Fill),
						style.Gap(8),
						style.Padding(4, 6),
						style.Radius(rRow),
						style.Background(style.Transparent),
						style.Hover(style.Background(p.wash)),
						hoverColorTransition,
						style.Align(style.Center),
						style.Overflow(style.Clip),
					).Role(ui.RoleButton).Label(cmd).Tooltip(tip)
					row.Children(func() {
						ui.Box().Style(
							style.Width(sz(6)),
							style.Height(sz(6)),
							style.Radius(full(sz(6))),
							style.Background(dotCol),
							style.NoShrink(true),
						)
						if it.StartedAtMs > 0 {
							ts := "[" + m.AppTimeSeconds(time.UnixMilli(it.StartedAtMs)) + "]"
							// 深层缩进窄分屏下允许次要时间戳先收缩，确保任务标题至少保留可读宽度。
							smallText(ts, p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true), style.Shrink(2), style.MinWidth(0))
						}
						ui.Row().Style(
							style.Padding(2, 6),
							style.Radius(rRow),
							style.Background(tagBg),
							style.Align(style.Center),
							style.NoShrink(true),
						).Children(func() {
							smallText(chatTaskKindLabel(m, it.Kind), tagFg, style.SingleLine(true))
						})
						smallText(cmd, rowTxtCol, style.Font(monoFont), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(sz(72)))
						smallText(chatTaskItemStatusLabel(m, it), statusCol, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
					})
					if s.OnClickItem != nil {
						row.OnClick(func() { s.OnClickItem(it) })
					}
				})
			}
			if extra := s.RunningCount - visibleRunning; extra > 0 {
				ui.Row().Key("chat-task-untracked").Style(
					style.Gap(8),
					style.Padding(4, 6),
					style.Align(style.Center),
				).Children(func() {
					ui.Box().Style(
						style.Width(sz(6)),
						style.Height(sz(6)),
						style.Radius(full(sz(6))),
						style.Background(p.sage),
						style.NoShrink(true),
					)
					smallText(m.ChatTasksMoreUntracked(extra), style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				})
			}
		})
	})
}

// chatTasksBarView 渲染可折叠的多级后台任务条，复用 chatTodoBarMotion / chatTodoListMotion 平滑进出场，
// 按 Depth * 12pt 缩进多级派发树，并在仅有近期已结束 worker 或失败任务时展示单行完成胶囊。
// 当提供 cfg.Read 时自动以双层门控保活外层 slot，避免展开/收起或状态刷新触发 240ms 双栏重影。
func chatTasksBarView(cfg chatTasksBarConfig) {
	slotKey := cmp.Or(cfg.SlotKey, "chat-tasks-bar-slot")
	if cfg.Read != nil {
		c := ui.Current()
		// 单次响应式周期只求值一次 cfg.Read，消除 7 个子块重复加锁、过滤与 FNV 哈希。
		snapMemo := ui.NewMemoFunc(cfg.Read, func(a, b chatTasksBarSnapshot) bool {
			return !a.Visible && !b.Visible
		})
		read := snapMemo.Get
		ui.Show(func() bool {
			return read().Visible
		}, func() {
			slot := ui.Box().Key(slotKey).Style(
				style.Width(style.Fill),
				style.Align(style.Center),
				style.NoShrink(true),
				style.Overflow(style.Clip),
				style.Dynamic(func() style.Attr {
					if read().MaxWidth > 0 {
						return style.Padding(0, 24)
					}
					return style.Padding(0)
				}),
				ui.Animate(chatTodoBarMotion),
				style.Enter(style.Of(style.Opacity(0), style.Translate(0, 4))),
				style.Exit(style.Of(style.Collapse(true), style.Opacity(0), style.Translate(0, -6))),
			)
			slot.Children(func() {
				inner := ui.Column().Style(
					style.Width(style.Fill),
					style.MinWidth(0),
					style.Dynamic(func() style.Attr {
						if mw := read().MaxWidth; mw > 0 {
							return style.MaxWidth(mw)
						}
						return style.Of()
					}),
				)
				inner.Children(func() {
					box := ui.Column().Key("chat-tasks-bar").Style(
						style.Dynamic(func() style.Attr {
							th := read().Theme
							if th == nil {
								th = currentTheme(c)
							}
							p := colors(th)
							return style.Of(
								style.Background(p.raised),
								style.BorderWidth(hairline),
								style.BorderColor(p.line),
							)
						}),
						style.Radius(rCard),
						style.Overflow(style.Clip),
					)
					elevCard(box)
					box.Children(func() {
						type headKey struct {
							sig       uint64
							collapsed bool
							theme     *ui.Theme
							locale    string
						}
						var lastHK headKey
						var headSnap chatTasksBarSnapshot
						ui.DynamicOn(func() headKey {
							s := read()
							if !s.Visible {
								return lastHK
							}
							headSnap = s
							lastHK = headKey{
								sig:       s.Sig,
								collapsed: s.Collapsed,
								theme:     s.Theme,
								locale:    s.Locale,
							}
							return lastHK
						}, func(_ headKey) {
							if !headSnap.Visible {
								return
							}
							renderChatTasksBarHeader(headSnap, cfg.Chevron)
						})

						ui.Show(func() bool {
							s := read()
							return s.Visible && !s.Collapsed
						}, func() {
							listWrap := ui.Column().Key("chat-tasks-list").Style(
								style.Width(style.Fill),
								style.Overflow(style.Clip),
								ui.Animate(chatTodoListMotion),
								style.Enter(style.Of(style.Opacity(0), style.Translate(0, -2))),
								style.Exit(style.Of(style.Collapse(true), style.Opacity(0))),
							)
							listWrap.Children(func() {
								type listKey struct {
									sig    uint64
									theme  *ui.Theme
									locale string
								}
								var lastLK listKey
								var listSnap chatTasksBarSnapshot
								ui.DynamicOn(func() listKey {
									s := read()
									if !s.Visible || s.Collapsed {
										return lastLK
									}
									listSnap = s
									lastLK = listKey{
										sig:    s.Sig,
										theme:  s.Theme,
										locale: s.Locale,
									}
									return lastLK
								}, func(_ listKey) {
									if !listSnap.Visible {
										return
									}
									renderChatTasksBarList(listSnap)
								})
							})
						})
					})
				})
			})
		})
		return
	}

	visible := chatFilterVisibleTasks(cfg.Items, cfg.Now)
	if cfg.RunningCount <= 0 && len(visible) == 0 {
		return
	}
	_, p := chatWidgetPalette(cfg.Theme)
	snap := chatTasksBarSnapshot{
		Visible:        true,
		RunningCount:   cfg.RunningCount,
		VisibleItems:   visible,
		Collapsed:      cfg.Collapsed,
		MaxWidth:       cfg.MaxWidth,
		Theme:          cfg.Theme,
		Msg:            cfg.Msg,
		OnToggle:       cfg.OnToggle,
		OnOpenTerminal: cfg.OnOpenTerminal,
		OnDismiss:      cfg.OnDismiss,
		OnClickItem:    cfg.OnClickItem,
	}

	slot := ui.Box().Key(slotKey).Style(
		style.Width(style.Fill),
		style.Align(style.Center),
		style.NoShrink(true),
		style.Overflow(style.Clip),
		ui.Animate(chatTodoBarMotion),
		style.Enter(style.Of(style.Opacity(0), style.Translate(0, 4))),
		style.Exit(style.Of(style.Collapse(true), style.Opacity(0), style.Translate(0, -6))),
	)
	if cfg.MaxWidth > 0 {
		slot.Style(style.Padding(0, 24))
	}
	slot.Children(func() {
		inner := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0))
		if cfg.MaxWidth > 0 {
			inner.Style(style.MaxWidth(cfg.MaxWidth))
		}
		inner.Children(func() {
			box := ui.Column().Key("chat-tasks-bar").Style(
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Radius(rCard),
				style.Overflow(style.Clip),
			)
			elevCard(box)
			box.Children(func() {
				renderChatTasksBarHeader(snap, cfg.Chevron)
				if !cfg.Collapsed {
					ui.Column().Key("chat-tasks-list").Style(
						style.Width(style.Fill),
						style.Overflow(style.Clip),
						ui.Animate(chatTodoListMotion),
						style.Enter(style.Of(style.Opacity(0), style.Translate(0, -2))),
						style.Exit(style.Of(style.Collapse(true), style.Opacity(0))),
					).Children(func() {
						renderChatTasksBarList(snap)
					})
				}
			})
		})
	})
}

// --- 8. 右侧波浪细线时间线导轨与锚定预览浮卡

type chatTimelineRailConfig struct {
	Turns           []chatTurnMarker
	TurnOrder       map[string]int
	VisibleTurnsSig *ui.Signal[chatVisibleTurnRange]
	ActiveTurnSig   *ui.Signal[string]
	Right           func() float32
	Top             func() float32
	Bottom          float32
	Theme           *ui.Theme
	Msg             *locales.Messages
	OnJump          func(msgID string)
}

// chatTimelineRailView 基于抽象 []chatTurnMarker 与可见区间信号渲染右侧波浪导轨与锚定预览浮卡，
// 供活跃会话、历史会话与后续机器人会话共用。
func chatTimelineRailView(cfg chatTimelineRailConfig) {
	turns := cfg.Turns
	if len(turns) < chatTimelineMinTurns {
		return
	}
	turnPos := cfg.TurnOrder
	if len(turnPos) == 0 {
		turnPos = make(map[string]int, len(turns))
		for _, tm := range turns {
			if tm.MsgID != "" {
				turnPos[tm.MsgID] = tm.Index
			}
		}
	}
	nearestSamplePos := func(targetIdx int) int {
		if targetIdx <= 0 || len(turns) == 0 {
			return -1
		}
		bestPos := 0
		bestDist := absInt(turns[0].Index - targetIdx)
		for i := 1; i < len(turns); i++ {
			if d := absInt(turns[i].Index - targetIdx); d < bestDist {
				bestDist = d
				bestPos = i
			}
		}
		return bestPos
	}
	resolveViewportBounds := func(r chatVisibleTurnRange, activeFallback string) (visFirst, visLast, nearFirst, nearLast int) {
		if r.firstID == "" && r.lastID == "" && activeFallback != "" {
			r = chatVisibleTurnRange{firstID: activeFallback, lastID: activeFallback}
		}
		visFirst = turnPos[r.firstID]
		visLast = turnPos[r.lastID]
		if visFirst == 0 && visLast == 0 {
			return 0, 0, -1, -1
		}
		if visFirst == 0 {
			visFirst = visLast
		}
		if visLast == 0 {
			visLast = visFirst
		}
		if visFirst > visLast {
			visFirst, visLast = visLast, visFirst
		}
		return visFirst, visLast, nearestSamplePos(visFirst), nearestSamplePos(visLast)
	}

	c := ui.Current()
	initDark := true
	if cfg.Theme != nil {
		initDark = cfg.Theme.Dark
	} else if th := currentTheme(c); th != nil {
		initDark = th.Dark
	}
	hovTurnSig := ui.NewSignal(-1)
	anim := newChatTimelineAnimator(len(turns))

	syncTargets := func(hi int, r chatVisibleTurnRange, activeFallback string, dark bool) {
		railHov := hi >= 0
		var visFirst, visLast, nearFirst, nearLast int
		if !railHov {
			visFirst, visLast, nearFirst, nearLast = resolveViewportBounds(r, activeFallback)
		}
		for i, tm := range turns {
			inView := false
			if !railHov && visFirst > 0 {
				inView = (tm.Index >= visFirst && tm.Index <= visLast) || i == nearFirst || i == nearLast
			}
			w := chatTimelineTickWidth(i, hi, tm.Weight)
			alpha := chatTimelineTickAlpha(dark, hi == i, railHov, inView)
			anim.setTarget(i, w, alpha)
		}
		anim.markReady()
	}

	var initRange chatVisibleTurnRange
	if cfg.VisibleTurnsSig != nil {
		initRange = cfg.VisibleTurnsSig.Peek()
	}
	initActive := ""
	if cfg.ActiveTurnSig != nil {
		initActive = cfg.ActiveTurnSig.Peek()
	}
	syncTargets(-1, initRange, initActive, initDark)

	bottomOff := cfg.Bottom
	if bottomOff <= 0 {
		bottomOff = chatTimelineRailBottom
	}
	rightFn := cfg.Right
	if rightFn == nil {
		rightFn = func() float32 { return float32(findBarRight - sessionColGap) }
	}
	topFn := cfg.Top
	if topFn == nil {
		topFn = func() float32 { return 16 }
	}

	var anchorEl ui.Element

	ui.Row().Key("chat-timeline-rail-wrap").Style(
		style.Position(style.Absolute),
		style.Right(rightFn),
		style.Top(topFn),
		style.Bottom(bottomOff),
		style.Align(style.Center),
	).PassThrough(true).Children(func() {
		ui.ScrollView().Key("chat-timeline-rail").Style(
			style.MaxHeight(style.Percent(100)),
		).Scrollbars(false).Children(func() {
			railCol := ui.Column().Style(
				style.Width(chatTimelineRailHitWidth),
				style.Padding(chatTimelineRailPadY, 0),
				style.Align(style.End),
				style.Cursor(style.CursorPointer),
			)
			railCol.Draw(func(p *ui.Painter, r ui.Rect) {
				if anim.step(p.Now(), p.ReduceMotion()) {
					p.RepaintNext()
				}
				tickR := float32(chatTimelineTickHeight) / 2
				rightEdge := r.X + r.W
				topOff := r.Y + chatTimelineRailPadY + (chatTimelineTickPitch-chatTimelineTickHeight)/2
				for i, w := range anim.curW {
					rect := ui.Rect{
						X: rightEdge - w,
						Y: topOff + float32(i)*chatTimelineTickPitch,
						W: w,
						H: chatTimelineTickHeight,
					}
					col := chatTimelineTickColorAlpha(anim.curA[i])
					if hiCol := turns[i].HighlightColor; hiCol.IsSet() {
						a := anim.curA[i]
						if a >= 0.999 {
							col = hiCol
						} else {
							col = chatTimelineHighlightColor(hiCol, a)
						}
					}
					p.Fill(rect, col, tickR)
				}
			})
			railCol.OnPointerMove(func(_, y float32) {
				idx := chatTimelinePointerIndex(y, len(turns))
				if idx >= 0 && hovTurnSig.Peek() != idx {
					hovTurnSig.Set(idx)
				}
			})
			railCol.OnHover(func(in bool) {
				if !in && hovTurnSig.Peek() != -1 {
					hovTurnSig.Set(-1)
				}
			})
			railCol.Children(func() {
				anchorEl = ui.Box().Style(
					style.Position(style.Absolute),
					style.Right(0),
					style.Width(chatTimelineRailHitWidth),
					style.Height(chatTimelineTickPitch),
					style.Top(func() float32 {
						hi := hovTurnSig.Get()
						if hi < 0 {
							hi = 0
						}
						return chatTimelineRailPadY + float32(hi)*chatTimelineTickPitch
					}),
				).PassThrough(true)

				for ti, turn := range turns {
					idx := ti
					tm := turn
					hit := ui.Box().Key("turn-dot-"+tm.MsgID).Style(
						style.Width(style.Fill),
						style.Height(chatTimelineTickPitch),
					).Role(ui.RoleButton)
					if cfg.Msg != nil {
						hit.Label(cfg.Msg.ChatTimelineTurnLabel(tm.Index, tm.Preview))
					} else {
						hit.Label(func() string {
							return locales.In(c.Locale()).ChatTimelineTurnLabel(tm.Index, tm.Preview)
						})
					}
					hit.OnHover(func(in bool) {
						if in && hovTurnSig.Peek() != idx {
							hovTurnSig.Set(idx)
						}
					})
					if cfg.OnJump != nil {
						hit.OnClick(func() {
							cfg.OnJump(tm.MsgID)
						})
					}
				}
			})

			type railDrawInput struct {
				hov    int
				vis    chatVisibleTurnRange
				active string
				dark   bool
			}
			ui.Watch(func() railDrawInput {
				var vis chatVisibleTurnRange
				if cfg.VisibleTurnsSig != nil {
					vis = cfg.VisibleTurnsSig.Get()
				}
				active := ""
				if cfg.ActiveTurnSig != nil {
					active = cfg.ActiveTurnSig.Get()
				}
				dark := initDark
				if th := currentTheme(c); th != nil {
					dark = th.Dark
				}
				return railDrawInput{hov: hovTurnSig.Get(), vis: vis, active: active, dark: dark}
			}, func(in, _ railDrawInput) {
				syncTargets(in.hov, in.vis, in.active, in.dark)
				if railCol.Valid() {
					railCol.Repaint()
				}
			})
		})

		ui.Show(func() bool {
			return hovTurnSig.Get() >= 0
		}, func() {
			if !anchorEl.Valid() {
				return
			}
			ui.AttachTo(anchorEl, ui.Placement{
				Side:       ui.SideLeft,
				Align:      style.Center,
				Offset:     chatTimelinePreviewOffset,
				EdgeMargin: 12,
			}, func(panel ui.Element) {
				chatTimelinePreviewSurfaceReactive(panel, true).Key("chat-timeline-preview").Style(
					style.Width(sz(chatTimelinePreviewWidth)),
					style.MaxWidth(sz(chatTimelinePreviewWidth)),
					style.Padding(12, 16),
				).PassThrough(true)
				panel.Children(func() {
					ui.DynamicOn(func() int {
						return hovTurnSig.Get()
					}, func(hi int) {
						if hi < 0 || hi >= len(turns) {
							return
						}
						tm := turns[hi]
						ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
							title := cmp.Or(tm.Title, tm.Preview)
							ui.Text(title).Style(
								style.FontSize(fsBody),
								style.FontWeight(style.Weight(fwMedium)),
								style.TextColor(style.Palette.Text),
								style.SingleLine(true),
								style.LineHeight(1.38),
							)
							if len(tm.ReplyLines) > 0 {
								ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
									singleBlock := len(tm.ReplyLines) == 1
									for li, rl := range tm.ReplyLines {
										maxLines := 2
										if singleBlock {
											maxLines = 3
										} else if li == 0 {
											maxLines = 2
										}
										switch rl.Kind {
										case chatReplyLineHeading:
											ui.Text(rl.Text).Style(
												style.FontSize(fsBody),
												style.FontWeight(style.Weight(fwMedium)),
												style.TextColor(style.Palette.TextMuted),
												style.MaxLines(1),
												style.LineHeight(1.42),
											)
										case chatReplyLineBullet:
											ui.Row().Style(
												style.Width(style.Fill),
												style.Padding(0, 0, 0, 6),
												style.Gap(6),
												style.Align(style.Start),
											).Children(func() {
												ui.Text("•").Style(
													style.FontSize(fsBody),
													style.TextColor(style.Palette.TextMuted),
													style.LineHeight(1.42),
													style.NoShrink(true),
												)
												ui.Text(rl.Text).Style(
													style.FontSize(fsBody),
													style.TextColor(style.Palette.TextMuted),
													style.MaxLines(maxLines),
													style.LineHeight(1.42),
													style.Grow(1),
													style.Shrink(1),
													style.MinWidth(0),
												)
											})
										default:
											ui.Text(rl.Text).Style(
												style.FontSize(fsBody),
												style.TextColor(style.Palette.TextMuted),
												style.MaxLines(maxLines),
												style.LineHeight(1.42),
											)
										}
									}
								})
							}
						})
					})
				})
			})
		})
	})
}

// --- 9. 228.5° 开环指针表盘上下文控件与弹出构成浮卡外壳

type chatContextBreakdownState struct {
	Known                bool
	Used                 int
	MaxTokens            int
	Percent              int
	HasPercent           bool
	Loading              bool
	Error                string
	AgentTitle           string
	HasData              bool
	Detailed             bool
	Categories           []rpc.SessionChatContextCategory
	Sections             []rpc.SessionChatContextSection
	ExpandedSections     map[string]bool
	AutoCompactEnabled   bool
	AutoCompactThreshold int
	AutoCompactRemaining int
	SupportsCompact      bool
	Compacting           bool
	CompactDisabled      bool
	CompactDisabledTip   string
}

type chatContextGaugeConfig struct {
	Key             string // 默认 "chat-ctx-meter"
	PopoverKey      string // 默认 "chat-ctx-popover"
	Known           bool
	Used            int
	Window          int
	Pct             int
	HasPct          bool
	Open            bool
	Animated        *bool
	Theme           *ui.Theme
	Msg             *locales.Messages
	OnToggle        func()
	OnDismiss       func()
	OnPressOutside  func()
	PopoverOpen     func() bool
	ReadBreakdown   func() chatContextBreakdownState
	OnRefresh       func()
	OnToggleSection func(sectionID string)
	OnCompact       func()
}

// chatContextGaugeControl 渲染 228.5° 开环指针表盘与等宽 Token 数入口按钮，并按需锚定弹出上下文构成明细浮卡。
func chatContextGaugeControl(cfg chatContextGaugeConfig) {
	_, p := chatWidgetPalette(cfg.Theme)
	m := chatWidgetMessages(cfg.Msg)

	ink := ctxUsageInk(p, cfg.Pct, cfg.HasPct)
	if cfg.Open {
		ink = style.Palette.Text
	}
	tip := m.ChatContextTitle()
	if cfg.Known && cfg.Used > 0 {
		if cfg.Window > 0 {
			tip = m.ChatModelContextUsage(formatTokenUpper(cfg.Used), formatTokenUpper(cfg.Window), cfg.Pct)
		} else {
			tip = m.ChatContextUsedOnly(formatTokenUpper(cfg.Used))
		}
	}

	bg := style.Transparent
	if cfg.Open {
		bg = p.wash
	}
	btn := ui.Row().Key(cmp.Or(cfg.Key, "chat-ctx-meter")).Style(
		style.Height(compactBox()),
		style.Padding(0, 6),
		style.Gap(4),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Background(bg),
		style.Hover(style.Background(p.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	pressable(btn)
	btn.Children(func() {
		chatContextGaugeIcon(iconSize, cfg.Pct, cfg.HasPct, cfg.Open, p)
		if cfg.Known && cfg.Used > 0 {
			smallText(formatTokenUpper(cfg.Used), ink, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true))
		}
	})
	if cfg.OnToggle != nil {
		btn.OnClick(cfg.OnToggle)
	}

	if cfg.ReadBreakdown == nil {
		return
	}
	mountPopover := func() {
		chatContextBreakdownPopover(btn, cfg)
	}
	if cfg.PopoverOpen != nil {
		ui.DynamicOn(cfg.PopoverOpen, func(open bool) {
			if !open {
				return
			}
			mountPopover()
		})
	} else if cfg.Open {
		mountPopover()
	}
}

func chatContextBreakdownPopover(anchor ui.Element, cfg chatContextGaugeConfig) {
	c := ui.Current()
	ui.AttachTo(anchor, ui.Placement{Side: ui.SideTop, Align: style.End, Offset: 4}, func(panel ui.Element) {
		panel.Key(cmp.Or(cfg.PopoverKey, "chat-ctx-popover")).Role(ui.RolePopup).Style(style.Cursor(style.CursorDefault))
		if cfg.Animated != nil {
			floatingOnceReactive(panel, cfg.Animated)
		} else {
			floatingReactive(panel)
		}
		panel.Style(
			style.Width(ctxPopoverWidth()),
			style.Padding(12),
			style.Gap(8),
		)
		if cfg.OnPressOutside != nil {
			panel.OnPressOutside(cfg.OnPressOutside)
		} else if cfg.OnDismiss != nil {
			panel.OnPressOutside(cfg.OnDismiss)
		}
		if cfg.OnDismiss != nil {
			panel.OverlayShortcut(0, ui.KeyEscape, cfg.OnDismiss)
			panel.OnShortcut(0, ui.KeyEscape, cfg.OnDismiss)
		}

		panel.Children(func() {
			ui.Dynamic(func() {
				st := cfg.ReadBreakdown()
				t, p := chatWidgetPalette(cfg.Theme)
				m := chatWidgetMessages(cfg.Msg)
				still := reduceMotion(c)

				ui.Column().Style(style.Gap(8)).Children(func() {
					// 1. 顶部标题与刷新按钮
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Text(m.ChatContextTitle()).Style(
							style.FontSize(fsBody),
							style.FontWeight(style.Weight(fwBold)),
							style.TextColor(style.Palette.Text),
							style.Grow(1),
						)
						if st.Loading {
							hexSpinnerWith(still, smallIcon(), style.Palette.TextMuted, m.CommonLoading())
						} else if cfg.OnRefresh != nil {
							pressable(iconButtonSized(iconRefresh, m.CommonRefresh(), miniBox(), fsSmall)).
								Key("chat-ctx-refresh").
								OnClick(cfg.OnRefresh)
						}
					})

					// 2. 总览行 + 多色分段进度条
					if st.Known {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							lead := m.ChatContextUsedOnly(formatTokenUpper(st.Used))
							if st.HasPercent {
								lead = m.ChatContextUsedPct(st.Percent)
							}
							ui.Text(lead).Style(
								style.FontSize(fsBody),
								style.FontWeight(style.Weight(fwMedium)),
								style.FontFeatures("tnum"),
								style.TextColor(style.Palette.Text),
								style.Grow(1),
							)
							if st.MaxTokens > 0 {
								right := formatTokenUpper(st.Used) + " / " + formatTokenUpper(st.MaxTokens)
								smallText(right, style.Palette.TextMuted, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true))
							} else if st.Used > 0 {
								smallText(formatTokenUpper(st.Used), style.Palette.TextMuted, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true))
							}
						})

						var barSegs []ctxBarSeg
						if len(st.Categories) > 0 {
							for _, cat := range st.Categories {
								if cat.Kind == "used" || cat.Kind == "buffer" {
									barSegs = append(barSegs, ctxBarSeg{
										tokens: cat.Tokens,
										color:  ctxCategoryColor(t, p, cat.ID, cat.Kind),
									})
								}
							}
						} else if st.Used > 0 {
							barSegs = append(barSegs, ctxBarSeg{
								tokens: st.Used,
								color:  ctxCategoryColor(t, p, "messages", "used"),
							})
						}
						barTotal := st.MaxTokens
						if barTotal <= 0 && st.Used > 0 {
							barTotal = st.Used
						}
						ctxSegmentedBar(t, p, barSegs, barTotal)
					} else if !st.Loading {
						smallText(m.ChatContextUnavailable(), style.Palette.TextMuted)
					}

					// 3. 分项列表 + 折叠明细清单
					ui.ScrollView().Key("chat-ctx-scroll").Style(style.MaxHeight(ctxListMaxH())).Children(func() {
						ui.Column().Style(style.Gap(2)).Children(func() {
							if st.Loading && !st.HasData {
								ui.Row().Style(style.Padding(6, 0), style.Gap(6), style.Align(style.Center)).Children(func() {
									hexSpinnerWith(still, smallIcon(), style.Palette.Accent, m.CommonLoading())
									smallText(m.ChatContextLoading(), style.Palette.TextMuted)
								})
							}
							if st.Error != "" && !st.HasData {
								smallText(st.Error, style.Palette.Danger)
							}
							if len(st.Categories) > 0 {
								var usedCats, capCats, defCats []rpc.SessionChatContextCategory
								for _, cat := range st.Categories {
									switch cat.Kind {
									case "used":
										usedCats = append(usedCats, cat)
									case "buffer", "free":
										capCats = append(capCats, cat)
									case "deferred":
										defCats = append(defCats, cat)
									default:
										usedCats = append(usedCats, cat)
									}
								}
								drawCategoryGroup := func(cats []rpc.SessionChatContextCategory) {
									for _, cat := range cats {
										col := ctxCategoryColor(t, p, cat.ID, cat.Kind)
										ui.Row().Key("ctx-cat-"+cat.ID).Style(style.Padding(2, 0), style.Gap(8), style.Align(style.Center)).Children(func() {
											ui.Box().Style(
												style.Width(ctxSwatchSize()),
												style.Height(ctxSwatchSize()),
												style.Radius(ctxSwatchRadius()),
												style.Background(col),
												style.NoShrink(true),
											)
											smallText(chatContextCategoryLabel(m, cat), style.Palette.TextMuted, style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true))
											smallText(formatTokenUpper(cat.Tokens), p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.Width(ctxTokenColW()), style.TextAlign(style.End), style.SingleLine(true), style.NoShrink(true))
											pctText := "—"
											pctCol := p.faint
											if cat.Percent != nil {
												pctText = formatContextPct(*cat.Percent)
												pctCol = style.Palette.Text
											}
											smallText(pctText, pctCol, style.Font(monoFont), style.FontFeatures("tnum"), style.Width(ctxPctColW()), style.TextAlign(style.End), style.SingleLine(true), style.NoShrink(true))
										})
									}
								}
								drawCategoryGroup(usedCats)
								if len(usedCats) > 0 && len(capCats) > 0 {
									ui.Box().Style(style.Height(8))
								}
								drawCategoryGroup(capCats)
								if (len(usedCats) > 0 || len(capCats) > 0) && len(defCats) > 0 {
									ui.Box().Style(style.Height(8))
								}
								drawCategoryGroup(defCats)
							}

							if st.HasData && !st.Detailed && len(st.Sections) > 0 {
								ui.Box().Style(style.Height(4))
								smallText(m.ChatContextSummaryNote(st.AgentTitle), p.faint)
							}

							if len(st.Sections) > 0 {
								ui.Box().Style(style.Height(4))
								for _, sec := range st.Sections {
									sec := sec
									expanded := st.ExpandedSections[sec.ID]
									secLabel := chatContextSectionLabel(m, sec)
									header := ui.Row().Key("ctx-sec-"+sec.ID).Style(
										style.Padding(4, 2),
										style.Gap(6),
										style.Radius(rRow),
										style.Align(style.Center),
										style.Hover(style.Background(p.wash)),
										hoverColorTransition,
									).Role(ui.RoleButton).Label(secLabel)
									header.Children(func() {
										chev := iconChevron
										if expanded {
											chev = iconDown
										}
										styledIcon(chev, fsSmall, p.faint)
										smallText(secLabel, style.Palette.TextMuted, style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true))
										smallText(fmt.Sprintf("%d", sec.Count), p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.NoShrink(true))
									})
									if cfg.OnToggleSection != nil {
										header.OnClick(func() { cfg.OnToggleSection(sec.ID) })
									}
									if expanded && len(sec.Items) > 0 {
										ui.ScrollView().Key("ctx-sec-items-"+sec.ID).Style(style.MaxHeight(ctxSectionItemsMaxH()), style.Padding(2, 0, 4, 16)).Children(func() {
											ui.Column().Style(style.Gap(2)).Children(func() {
												for idx, it := range sec.Items {
													row := ui.Row().Key(fmt.Sprintf("ctx-item-%s-%d", sec.ID, idx)).Style(style.Padding(2, 4), style.Gap(8), style.Align(style.Center))
													if it.Detail != "" && it.Detail != it.Name {
														row.Tooltip(it.Detail)
													}
													row.Children(func() {
														smallText(it.Name, style.Palette.Text, style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true))
														if it.Tokens > 0 {
															smallText(formatTokenUpper(it.Tokens), p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
														} else if it.Source != "" {
															smallText(it.Source, p.faint, style.SingleLine(true), style.NoShrink(true))
														}
													})
												}
											})
										})
									}
								}
							}
						})
					})

					// 4. 底部自动压缩余量与压缩操作按钮
					hlineColor(p.line)
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
							if st.AutoCompactEnabled && st.AutoCompactThreshold > 0 {
								if st.AutoCompactRemaining > 0 {
									smallText(m.ChatContextUntilCompact(formatTokenUpper(st.AutoCompactRemaining)), p.faint, style.FontFeatures("tnum"), style.SingleLine(true))
								} else {
									smallText(m.ChatContextAutoCompactReady(), p.honey, style.SingleLine(true))
								}
							}
						})
						if st.SupportsCompact && cfg.OnCompact != nil {
							btnLabel := m.ChatContextCompactSession()
							if st.Compacting {
								btnLabel = m.ChatContextCompacting()
							}
							btn := ui.Row().Key("chat-ctx-compact-btn").Style(
								style.Height(compactBox()),
								style.Padding(0, 12),
								style.Gap(6),
								style.Radius(rControl),
								style.Align(style.Center),
								style.Background(p.fill),
								style.Hover(style.Background(p.fillHi)),
								hoverColorTransition,
								style.BorderWidth(hairline),
								style.BorderColor(p.line),
								style.NoShrink(true),
							).Role(ui.RoleButton).Label(btnLabel)
							if st.CompactDisabled {
								btn.Disabled(true)
								if st.CompactDisabledTip != "" {
									btn.Tooltip(st.CompactDisabledTip)
								}
							}
							pressable(btn)
							btn.Children(func() {
								if st.Compacting {
									hexSpinnerWith(still, fsSmall, style.Palette.TextMuted, m.ChatContextCompacting())
								}
								fg := style.Palette.Text
								if st.CompactDisabled {
									fg = p.faint
								}
								smallText(btnLabel, fg, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
							})
							if !st.CompactDisabled {
								btn.OnClick(cfg.OnCompact)
							}
						}
					})
				})
			})
		})
	})
}
