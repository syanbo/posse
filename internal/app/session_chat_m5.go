package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

const maxChatInputHistory = 50

// --- B 面内查找（⌘F / ⌘G / ⇧⌘G / Esc）

type chatFindMatch struct {
	RowID string
	MsgID string
}

// computeChatFindMatches 对整个已加载对话流（用户/助手正文、思考与工具摘要/输出）执行不区分大小写检索，
// 使虚拟列表 ui.List 中未挂载的屏幕外消息也能计入精确命中总数并支持一键跳转。
func computeChatFindMatches(model *chatTranscriptModel, query string) []chatFindMatch {
	q := strings.ToLower(strings.TrimSpace(query))
	if model == nil || q == "" {
		return nil
	}
	var out []chatFindMatch
	for _, node := range model.Nodes {
		if node.IsSteps && node.Group != nil {
			g := node.Group
			matched := false
			for _, it := range g.Items {
				if strings.Contains(strings.ToLower(it.Text), q) ||
					strings.Contains(strings.ToLower(it.Summary), q) ||
					strings.Contains(strings.ToLower(it.ToolName), q) ||
					strings.Contains(strings.ToLower(it.Output), q) {
					matched = true
					break
				}
			}
			if matched {
				out = append(out, chatFindMatch{RowID: g.ID, MsgID: g.MsgID})
			}
			continue
		}
		if strings.Contains(strings.ToLower(node.Entry.text), q) {
			out = append(out, chatFindMatch{RowID: node.Entry.id, MsgID: node.Entry.msgID})
		}
	}
	return out
}

func (cv *sessionCardView) bumpFind() {
	if cv != nil && cv.findSig != nil {
		cv.findSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (cv *sessionCardView) chatFindWords() []string {
	if cv == nil || !cv.findOpen {
		return nil
	}
	q := strings.TrimSpace(strings.ReplaceAll(cv.findQuery, "\x00", ""))
	if q == "" {
		return nil
	}
	return []string{strings.ToLower(q)}
}

func (a *app) recomputeChatFind(cv *sessionCardView, resetCur, scroll bool) {
	if cv == nil {
		return
	}
	if !cv.findOpen || strings.TrimSpace(cv.findQuery) == "" {
		cv.findMatches = nil
		cv.findCur = 0
		return
	}
	// 非重置模式下先记录旧命中行 ID，防止向上前插旧历史页时高亮项发生下标漂移。
	prevRowID := ""
	if !resetCur && cv.findCur >= 0 && cv.findCur < len(cv.findMatches) {
		prevRowID = cv.findMatches[cv.findCur].RowID
	}
	cv.findMatches = computeChatFindMatches(cv.chatModel, cv.findQuery)
	if len(cv.findMatches) == 0 {
		cv.findCur = 0
		return
	}
	if resetCur {
		cv.findCur = 0
	} else if prevRowID != "" {
		if idx := slices.IndexFunc(cv.findMatches, func(m chatFindMatch) bool { return m.RowID == prevRowID }); idx >= 0 {
			cv.findCur = idx
		} else if cv.findCur < 0 || cv.findCur >= len(cv.findMatches) {
			cv.findCur = 0
		}
	} else if cv.findCur < 0 || cv.findCur >= len(cv.findMatches) {
		cv.findCur = 0
	}
	if scroll {
		cv.pendingScrollRowID = cv.findMatches[cv.findCur].RowID
		cv.pendingScrollAlign = style.Center
	}
}

func (a *app) openChatFind(cv *sessionCardView) {
	if cv == nil {
		return
	}
	cv.findOpen = true
	cv.findFocus = true
	if cv.findOpenSig != nil {
		cv.findOpenSig.Set(true)
	}
	if cv.findFocusSig != nil {
		cv.findFocusSig.Update(func(n uint64) uint64 { return n + 1 })
	}
	a.recomputeChatFind(cv, false, true)
	cv.bumpFind()
	cv.notifyDirty(a)
}

func (a *app) closeChatFind(cv *sessionCardView) {
	if cv == nil || !cv.findOpen {
		return
	}
	cv.findOpen = false
	cv.findFocus = false
	cv.findFocused = false
	cv.findInputEl = nil
	cv.findAnimated = false
	cv.findMatches = nil
	cv.findCur = 0
	if cv.findOpenSig != nil {
		cv.findOpenSig.Set(false)
	}
	cv.bumpFind()
	cv.notifyDirty(a)
	cv.focusChatBest()
}

func (a *app) stepChatFind(cv *sessionCardView, delta int) {
	if cv == nil || !cv.findOpen {
		return
	}
	a.recomputeChatFind(cv, false, false)
	if len(cv.findMatches) == 0 {
		cv.bumpFind()
		return
	}
	n := len(cv.findMatches)
	cv.findCur = ((cv.findCur+delta)%n + n) % n
	cv.pendingScrollRowID = cv.findMatches[cv.findCur].RowID
	cv.pendingScrollAlign = style.Center
	cv.bumpFind()
	cv.notifyDirty(a)
}

// chatFindBar 对齐 termFindBar：独立于外层 reactive 稳定挂载，仅随 findOpenSig / 主题 / 语言重建，
// 确保 Enter / ⌘G / 流式新消息 / Agent 状态刷新时输入框不重建、不丢焦点，且主动让开右上角 sessionButtons 列宽。
func (a *app) chatFindBar(c *ui.Context, termID string, cv *sessionCardView, paneIdx int, inFocusedPane func() bool) {
	type findMountKey struct {
		open   bool
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() findMountKey {
		open := cv.findOpenSig != nil && cv.findOpenSig.Get()
		if !open {
			return findMountKey{}
		}
		return findMountKey{
			open:   true,
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
	}, func(k findMountKey) {
		if !k.open {
			cv.findInputEl = nil
			cv.findFocused = false
			return
		}
		wasFocused := cv.findFocused || (cv.findInputEl != nil && cv.findInputEl.Valid() && cv.findInputEl.Focused())
		shouldFocus := (cv.findFocus && (inFocusedPane == nil || inFocusedPane())) || wasFocused
		querySig := ui.NewSignal(cv.findQuery)
		m := L()
		panel := floatingOnce(ui.Column().Key("chat-find").Style(
			style.Position(style.Absolute),
			style.Top(8),
			style.Right(func() float32 {
				if cv.readOnly {
					a.sigs.track()
					right := float32(findBarRight)
					if paneIdx >= 0 && paneIdx < len(a.cols) && a.cols[paneIdx].right {
						if shown := a.rightPanelShown(); shown > 0 {
							right += shown * (panelWidth + sessionColGap)
						}
					}
					return right
				}
				a.sigs.track()
				rightmost := paneIdx >= 0 && paneIdx < len(a.cols) && a.cols[paneIdx].right
				if col := a.colOf(termID); col >= 0 && col < len(a.cols) {
					rightmost = a.cols[col].right
				}
				right := float32(findBarRight)
				if rightmost {
					if shown := a.rightPanelShown(); shown > 0 {
						right += shown * (panelWidth + sessionColGap)
					}
				}
				if _, cur := a.findTerminal(termID); cur != nil && (cur.Agent != "" || a.taskByWorker(cur.ID) != nil) && !a.state.SessionButtonsHidden {
					right += sessionColWidth()
				}
				return right
			}),
			style.Padding(4),
			style.Gap(2),
		), &cv.findAnimated).Role(ui.RoleToolbar).Label(m.ChatFindPlaceholder())

		var in *ui.TextInputElement
		panel.Children(func() {
			ui.Row().Style(style.Gap(2), style.Align(style.Center)).Children(func() {
				in = fieldBox(querySig, &cv.findQuery, m.ChatFindPlaceholder(), 220, 220, false, nil)
				cv.findInputEl = in
				in.OnFocus(func(on bool) {
					cv.findFocused = on
				})
				curIn := in
				ui.OnCleanup(func() {
					if curIn != nil && curIn.Valid() && curIn.Focused() {
						// 主题/语言切换触发重建时，保留拆卸前的焦点状态，供紧接着构建的新输入框恢复。
						cv.findFocused = true
					}
					if cv.findInputEl == curIn {
						cv.findInputEl = nil
					}
				})
				if shouldFocus {
					in.AutoFocus()
					cv.findFocus = false
				}
				in.OnChange(func() {
					cv.findQuery = querySig.Peek()
					a.recomputeChatFind(cv, true, true)
					cv.bumpFind()
					cv.notifyDirty(a)
				})
				in.OnShortcut(ui.Shift, ui.KeyEnter, func() {
					a.stepChatFind(cv, -1)
				})
				in.OnSubmit(func() {
					a.stepChatFind(cv, 1)
				})
				in.OnShortcut(0, ui.KeyEscape, func() {
					a.closeChatFind(cv)
				})

				// 命中计数单独订阅 findSig，更新时不重建输入框。
				ui.DynamicOn(func() [3]int {
					if cv.findSig != nil {
						cv.findSig.Get()
					}
					if strings.TrimSpace(cv.findQuery) == "" {
						return [3]int{0, 0, 0}
					}
					return [3]int{1, cv.findCur, len(cv.findMatches)}
				}, func(st [3]int) {
					txt := ""
					if st[0] != 0 {
						if st[2] == 0 {
							txt = L().FilesFindNoResults()
						} else {
							txt = fmt.Sprintf("%d/%d", st[1]+1, st[2])
						}
					}
					ui.Text(txt).Style(
						style.FontSize(fsSmall),
						style.FontFeatures("tnum"),
						style.TextColor(style.Palette.TextMuted),
						style.MinWidth(sz(56)),
						style.TextAlign(style.Center),
					).Role(ui.RoleStatus)
				})

				upTip := a.withKey(m.FilesFindPrevious(), "editor.findPrevious")
				downTip := a.withKey(m.FilesFindNext(), "editor.findNext")
				iconButtonSized(iconArrowUp, upTip, compactBox(), smallIcon()).KeepFocus().OnClick(func() {
					a.stepChatFind(cv, -1)
				})
				iconButtonSized(iconArrowDown, downTip, compactBox(), smallIcon()).KeepFocus().OnClick(func() {
					a.stepChatFind(cv, 1)
				})
				iconButtonSized(iconClose, m.FilesFindClose(), compactBox(), smallIcon()).OnClick(func() {
					a.closeChatFind(cv)
				})
			})
		})

		if cv.findFocusSig != nil {
			ui.Watch(cv.findFocusSig.Get, func(_, _ uint64) {
				if in != nil && in.Valid() {
					if querySig.Peek() != cv.findQuery {
						querySig.Set(cv.findQuery)
					}
					in.Focus()
					cv.findFocus = false
				}
			})
		}
	})
}

// --- 审批卡片键盘快选（↑/↓/Enter 与 1–4 直选）及长命令折叠

type chatPermOption struct {
	Behavior string
	Label    string
	Detail   string
	Tip      string
	Kind     string // "accent" | "neutral" | "danger"
}

func chatPermOptions(m locales.Messages, perm rpc.SessionChatPerm) []chatPermOption {
	return chatPermOptionsFrom(m, perm.AllowRoundEligible, perm.RuleLabel)
}

// foldChatCommandLines 在权限命令超过 12 行时默认折叠到前 12 行，返回截断正文与被折叠行数。
func foldChatCommandLines(body string, expanded bool) (shown string, foldedCount int) {
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if expanded || len(lines) <= chatPermCmdFoldLines {
		return body, 0
	}
	return strings.Join(lines[:chatPermCmdFoldLines], "\n"), len(lines) - chatPermCmdFoldLines
}

// handleChatPermKey 在待审批卡片存在且输入为空、无 IME 组合态时，响应 ↑/↓/←/→、Enter 与 1–4 快速裁决首条权限。
func (a *app) handleChatPermKey(termID string, cv *sessionCardView, key ui.Key, mods ui.Modifiers) bool {
	if mods != 0 || cv == nil || !cv.chatHasPendingPermissions() || cv.findOpen || cv.termPeekOpen {
		return false
	}
	if !a.request().canWrite() {
		return false
	}
	// 严格校验 Composer 处于纯空草稿且非输入法组合态，防止输入含 1–4 的文字或斜杠筛选时误触审批。
	curText := cv.comp.text
	if cv.comp.textSig != nil {
		curText = cv.comp.textSig.Peek()
	}
	if strings.TrimSpace(curText) != "" || len(cv.comp.atts) > 0 || len(cv.comp.cites) > 0 {
		return false
	}
	if cv.comp.inputEl != nil && cv.comp.inputEl.Valid() && cv.comp.inputEl.Composing() {
		return false
	}
	perms := cv.store.State().Permissions
	if len(perms) == 0 {
		return false
	}
	perm := perms[0]
	if cv.permBusy[perm.ID] {
		return false
	}
	opts := chatPermOptions(appL(), perm)
	if len(opts) == 0 {
		return false
	}
	if cv.permFocusID != perm.ID {
		cv.permFocusID = perm.ID
		cv.permFocusIdx = 0
	}
	if cv.permFocusIdx < 0 || cv.permFocusIdx >= len(opts) {
		cv.permFocusIdx = 0
	}

	switch key {
	case ui.KeyUp, ui.KeyLeft:
		cv.permFocusIdx = (cv.permFocusIdx - 1 + len(opts)) % len(opts)
		cv.permFocusScroll = true
		cv.permUIRev++
		a.markCardViewDirty()
		return true
	case ui.KeyDown, ui.KeyRight:
		cv.permFocusIdx = (cv.permFocusIdx + 1) % len(opts)
		cv.permFocusScroll = true
		cv.permUIRev++
		a.markCardViewDirty()
		return true
	case ui.KeyEnter:
		a.decideChatPermission(termID, cv, perm.ID, opts[cv.permFocusIdx].Behavior)
		return true
	case ui.Key1, ui.Key2, ui.Key3, ui.Key4:
		idx := int(key - ui.Key1)
		if idx >= 0 && idx < len(opts) {
			cv.permFocusIdx = idx
			a.decideChatPermission(termID, cv, perm.ID, opts[idx].Behavior)
			return true
		}
	}
	return false
}

// --- 终端实时画面速览弹窗（无需离开对话视图即可核对底层 PTY 完整提示）

func (cv *sessionCardView) bumpTermPeek() {
	if cv != nil && cv.termPeekSig != nil {
		cv.termPeekSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (cv *sessionCardView) focusChatBest() {
	if cv == nil {
		return
	}
	if in := cv.comp.inputEl; in != nil && in.Valid() {
		in.Focus()
		return
	}
	if cv.paneEl.Valid() {
		cv.paneEl.Focus()
	}
}

func (a *app) openChatTermPeek(termID string, cv *sessionCardView) {
	if cv == nil {
		return
	}
	cv.termPeekOpen = true
	cv.termPeekLines = nil
	cv.termPeekErr = ""
	if cv.termPeekOpenSig != nil {
		cv.termPeekOpenSig.Set(true)
	}
	a.refreshChatTermPeek(termID, cv)
}

func (a *app) closeChatTermPeek(cv *sessionCardView) {
	if cv == nil || !cv.termPeekOpen {
		return
	}
	cv.termPeekOpen = false
	cv.termPeekLoading = false
	cv.termPeekLines = nil
	cv.termPeekErr = ""
	cv.termPeekSeq++
	if cv.termPeekOpenSig != nil {
		cv.termPeekOpenSig.Set(false)
	}
	cv.bumpTermPeek()
	cv.focusChatBest()
}

func (a *app) refreshChatTermPeek(termID string, cv *sessionCardView) {
	if cv == nil {
		return
	}
	r := a.request()
	if r.client == nil {
		cv.termPeekLoading = false
		cv.termPeekErr = errtext.Text(rpc.Errorf(rpc.CodeInternal, "disconnected"))
		cv.bumpTermPeek()
		return
	}
	cv.termPeekSeq++
	seq := cv.termPeekSeq
	cv.termPeekLoading = true
	cv.termPeekErr = ""
	cv.bumpTermPeek()

	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 8*time.Second)
		var res struct {
			Lines []string `json:"lines"`
		}
		err := r.invoke(ctx, "terminal.read", map[string]any{"terminal": termID, "screen": true}, &res)
		cancel()
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv || cv.termPeekSeq != seq || !cv.termPeekOpen {
				return
			}
			cv.termPeekLoading = false
			if err != nil {
				cv.termPeekErr = errtext.Text(err)
			} else {
				// 裁剪末尾纯空行，保留终端顶部与有效提示区域。
				lines := slices.Clone(res.Lines)
				for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
					lines = lines[:len(lines)-1]
				}
				cv.termPeekLines = lines
			}
			cv.bumpTermPeek()
		})
	}()
}

// chatTermPeekOverlay 使用外层 ui.Show 保持弹窗稳定挂载与焦点不丢失，打开期间挂接 Esc 关闭快捷键。
func (a *app) chatTermPeekOverlay(c *ui.Context, termID string, cv *sessionCardView) {
	ui.Show(func() bool {
		return cv.termPeekOpenSig != nil && cv.termPeekOpenSig.Get()
	}, func() {
		_, p := curPalette()
		m := L()
		ui.Shortcut(0, ui.KeyEscape, func() {
			if cv.termPeekOpen {
				a.closeChatTermPeek(cv)
			}
		})
		ui.Box().Key("chat-term-peek-backdrop").Style(
			style.Position(style.Absolute),
			style.Top(0),
			style.Right(0),
			style.Bottom(0),
			style.Left(0),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Padding(20),
		).PassThrough(true).Children(func() {
			panel := floatingStatic(ui.Column().Key("chat-term-peek-card").Style(
				style.Width(style.Fill),
				style.MaxWidth(chatTermPeekWidth),
				style.MaxHeight(chatTermPeekMaxH),
				style.Padding(12),
				style.Gap(8),
				style.Overflow(style.Clip),
			)).Role(ui.RoleDialog).Label(m.ChatPeekTerminalTitle()).Focusable().FocusRing(false)
			panel.AutoFocus()
			panel.OnKey(func(ev ui.KeyEvent) bool {
				if ev.Mods == 0 && ev.Key == ui.KeyEscape {
					a.closeChatTermPeek(cv)
					return true
				}
				return false
			})
			panel.Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					styledIcon(iconTerminal, smallIcon(), p.faint)
					smallText(m.ChatPeekTerminalTitle(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					ui.DynamicOn(func() bool {
						if cv.termPeekSig != nil {
							cv.termPeekSig.Get()
						}
						return cv.termPeekLoading
					}, func(loading bool) {
						if loading {
							hexSpinner(fsSmall, style.Palette.Accent, m.ChatPeekTerminalLoading())
						}
						pressable(iconButtonSized(iconRefresh, m.ChatPeekTerminalRefresh(), compactBox(), smallIcon()).Disabled(loading)).
							Key("chat-peek-refresh").KeepFocus().OnClick(func() {
							if !loading {
								a.refreshChatTermPeek(termID, cv)
							}
						})
					})
					pressable(compactButton(m.CardHandleInTerminal())).Key("chat-peek-switch").OnClick(func() {
						a.closeChatTermPeek(cv)
						a.setCardMode(termID, false)
					})
					pressable(iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon())).Key("chat-peek-close").OnClick(func() {
						a.closeChatTermPeek(cv)
					})
				})
				hline()
				ui.DynamicOn(func() uint64 {
					if cv.termPeekSig != nil {
						return cv.termPeekSig.Get()
					}
					return 0
				}, func(_ uint64) {
					_, pal := curPalette()
					msg := L()
					switch {
					case cv.termPeekLoading && len(cv.termPeekLines) == 0:
						ui.Row().Style(style.Padding(12), style.Gap(8), style.Align(style.Center)).Children(func() {
							hexSpinner(fsSmall, style.Palette.Accent, msg.ChatPeekTerminalLoading())
							smallText(msg.ChatPeekTerminalLoading(), style.Palette.TextMuted)
						})
					case cv.termPeekErr != "":
						smallText(cv.termPeekErr, style.Palette.Danger, style.Padding(8))
					case len(cv.termPeekLines) == 0:
						smallText(msg.ChatPeekTerminalEmpty(), style.Palette.TextMuted, style.Padding(8))
					default:
						body := strings.Join(cv.termPeekLines, "\n")
						ui.ScrollView().Style(
							style.Width(style.Fill),
							style.Grow(1),
							style.MinHeight(sz(120)),
							style.MaxHeight(sz(290)),
							style.Radius(rControl),
							style.Background(pal.code),
							style.BorderWidth(hairline),
							style.BorderColor(pal.line),
						).Children(func() {
							ui.Box().Style(style.Padding(8, 12)).Children(func() {
								ui.Text(body).Style(
									style.FontSize(fsSmall),
									style.Font(monoFont),
									style.TextColor(style.Palette.Text),
									style.LineHeight(1.45),
								).Selectable()
							})
						})
					}
				})
			})
		})
	})
}

// --- 正文文件路径链接解析（点击 Markdown 里的本地路径或 file:// 链接直接跳转编辑器对应行）

// hasNonFileScheme 拦截 javascript:/data:/mailto:/tel:/about: 等非本地文件 URI scheme，
// 同时放行 Windows 单字母盘符（C:/、C:\）与 path:line（冒号后为正整数行号）。
func hasNonFileScheme(s string) bool {
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return false
	}
	// Windows 盘符如 C:/foo 或 C:\foo
	if colon == 1 && isASCIIAlpha(s[0]) && len(s) > 2 && (s[2] == '/' || s[2] == '\\') {
		return false
	}
	prefix := s[:colon]
	if !isASCIIAlpha(prefix[0]) {
		return false
	}
	for i := 1; i < len(prefix); i++ {
		c := prefix[i]
		if !isASCIIAlpha(c) && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	// 仅当冒号前含路径分隔符或扩展名点（如 foo.go:42、dir/file:10）且冒号后为正整数时，
	// 视为文件路径加行号；避免 tel:123456 这类无点无斜杠 URI scheme 被误判为文件行号。
	if strings.ContainsAny(prefix, "/\\.") {
		rest := s[colon+1:]
		if rest != "" {
			head, tail, hasSecond := strings.Cut(rest, ":")
			if n1, err1 := strconv.Atoi(head); err1 == nil && n1 > 0 {
				if !hasSecond {
					return false
				}
				if n2, err2 := strconv.Atoi(tail); err2 == nil && n2 > 0 {
					return false
				}
			}
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// parseChatFileLinkTarget 解析 Markdown 链接目标，提取本地路径及可选行号（支持 path:42、path:42:5、path#L42-L50、file:///...）。
func parseChatFileLinkTarget(raw string) (path string, line int, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "#") || strings.ContainsRune(s, 0) {
		return "", 0, false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "file://") {
		u, err := url.Parse(s)
		if err != nil || u.Path == "" {
			return "", 0, false
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			return "", 0, false
		}
		if frag := strings.TrimSpace(u.Fragment); frag != "" {
			line = parseLineFragment(frag)
		}
		s = u.Path
		if len(s) >= 3 && s[0] == '/' && isASCIIAlpha(s[1]) && s[2] == ':' {
			s = s[1:]
		}
	} else {
		if strings.Contains(s, "://") {
			return "", 0, false
		}
		if base, frag, hasFrag := strings.Cut(s, "#"); hasFrag {
			line = parseLineFragment(frag)
			s = base
		}
		if base, _, hasQuery := strings.Cut(s, "?"); hasQuery {
			s = base
		}
		if hasNonFileScheme(s) {
			return "", 0, false
		}
		if unesc, err := url.PathUnescape(s); err == nil {
			s = unesc
		}
		if strings.ContainsRune(s, 0) {
			return "", 0, false
		}
	}
	if line == 0 {
		s, line = splitTrailingColonLine(s)
	}
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsRune(s, 0) {
		return "", 0, false
	}
	return filepath.Clean(s), line, true
}

func parseLineFragment(frag string) int {
	frag = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(frag), "L"), "l")
	if idx := strings.IndexAny(frag, "-:,"); idx >= 0 {
		frag = frag[:idx]
	}
	if n, err := strconv.Atoi(frag); err == nil && n > 0 {
		return n
	}
	return 0
}

func splitTrailingColonLine(s string) (string, int) {
	// 支持 foo.go:42 与 foo.go:42:10
	lastColon := strings.LastIndex(s, ":")
	if lastColon <= 0 {
		return s, 0
	}
	tail := s[lastColon+1:]
	n1, err1 := strconv.Atoi(tail)
	if err1 != nil || n1 <= 0 {
		return s, 0
	}
	head := s[:lastColon]
	if prevColon := strings.LastIndex(head, ":"); prevColon > 0 {
		if n2, err2 := strconv.Atoi(head[prevColon+1:]); err2 == nil && n2 > 0 {
			return head[:prevColon], n2
		}
	}
	return head, n1
}

func (a *app) localChatPathInfo(absPath string) (exists, isDir bool) {
	if absPath == "" || a.remoteHost() {
		return false, false
	}
	if c, ok := a.chatFileChecks[absPath]; ok && time.Since(c.at) < linkCheckTTL {
		return c.ok, c.isDir
	}
	fi, err := os.Stat(absPath)
	ok := err == nil
	dir := err == nil && fi.IsDir()
	if a.chatFileChecks == nil || len(a.chatFileChecks) > 512 {
		a.chatFileChecks = map[string]linkCheck{}
	}
	a.chatFileChecks[absPath] = linkCheck{ok: ok, isDir: dir, at: time.Now()}
	return ok, dir
}

func (a *app) localChatFileExists(absPath string) bool {
	ok, isDir := a.localChatPathInfo(absPath)
	return ok && !isDir
}

// looksLikeChatCodeFilePath 判断反引号里的片段是否像本地文件或目录路径，先在内存里过滤掉命令、ID 和普通标识符，避免无谓 stat。
func looksLikeChatCodeFilePath(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 260 || strings.HasPrefix(s, "-") || strings.Contains(s, "://") {
		return false
	}
	if strings.ContainsAny(s, " \t\n\r") {
		return false
	}
	relOrAbs, _, ok := parseChatFileLinkTarget(s)
	if !ok || relOrAbs == "" || relOrAbs == "." || relOrAbs == ".." || relOrAbs == "/" {
		return false
	}
	if strings.ContainsAny(relOrAbs, "/\\") {
		return true
	}
	base := strings.ToLower(filepath.Base(relOrAbs))
	if _, known := kindByName[base]; known {
		return true
	}
	ext := filepath.Ext(base)
	return ext != "" && ext != base
}

func chatCardClickPos(cv *sessionCardView) linkClickPos {
	if cv == nil || !cv.paneEl.Valid() {
		return linkClickPos{}
	}
	pt, ok := cv.paneEl.Pointer()
	if !ok {
		return linkClickPos{}
	}
	b := cv.paneEl.Bounds()
	x, y := pt.X, pt.Y
	if b.W > 0 {
		x = max(0, min(x, b.W))
	}
	if b.H > 0 {
		y = max(0, min(y, b.H))
	}
	return linkClickPos{x: x, y: y, ok: true}
}

func (a *app) chatLinkActionModes() (direct, system bool) {
	var mods ui.Modifiers
	if ui.InWindow() {
		mods = ui.Current().Modifiers()
	}
	system = mods&ui.Cmd != 0 && mods&ui.Shift != 0
	direct = !system && (mods&ui.Cmd != 0) != a.state.LinkClickOpens
	if a.state.LinkSwapSystem {
		direct, system = system, direct
	}
	return direct, system
}

// openChatFileLink 在会话模式点击 Markdown 文件链接/路径芯片时沿用终端 A 面的 linkCard 设定：
// 单击弹操作卡片，⌘+点击直接打开，⇧⌘+点击交给系统，并遵循 LinkClickOpens / LinkSwapSystem 设置。
func (a *app) openChatFileLink(termID string, cv *sessionCardView, absPath string, line int) {
	if termID == "" || cv == nil || !cv.paneEl.Valid() {
		a.openChangedChatFileFor(termID, cv, absPath, line)
		return
	}
	ws, _ := a.findTerminal(termID)
	direct, system := a.chatLinkActionModes()
	a.openResolvedLink(ws, termID, absPath, line, direct, system, chatCardClickPos(cv))
}

// chatMarkdownWebLinkFor 在会话模式点击 Markdown 网页链接时沿用终端 A 面的 linkCard 设定。
func (a *app) chatMarkdownWebLinkFor(termID string, cv *sessionCardView) func(string) {
	if termID == "" || cv == nil {
		return nil
	}
	return func(rawURL string) {
		if !cv.paneEl.Valid() {
			if c := a.uiContext(); c != nil {
				c.OpenURL(rawURL)
			}
			return
		}
		ws, _ := a.findTerminal(termID)
		direct, system := a.chatLinkActionModes()
		clickPos := chatCardClickPos(cv)
		switch {
		case system:
			if c := a.uiContext(); c != nil {
				c.OpenURL(rawURL)
			}
		case !direct:
			a.linkCard = &linkCard{url: rawURL, ws: ws, term: termID, x: clickPos.x, y: clickPos.y, placed: clickPos.ok}
			a.markDirty()
		case isWebURL(rawURL) && ws != nil:
			a.openWebFrom(ws, rawURL, termID)
		default:
			if c := a.uiContext(); c != nil {
				c.OpenURL(rawURL)
			}
		}
	}
}

func (a *app) chatMarkdownFileLink(termID string) func(string) func() {
	return a.chatMarkdownFileLinkFor(termID, nil)
}

func (a *app) chatMarkdownFileLinkFor(termID string, cv *sessionCardView) func(string) func() {
	return func(target string) func() {
		relOrAbs, line, ok := parseChatFileLinkTarget(target)
		if !ok {
			return nil
		}
		abs := a.resolveChatFilePathFor(termID, cv, relOrAbs)
		if abs == "" {
			return nil
		}
		if !a.remoteHost() {
			if exists, _ := a.localChatPathInfo(abs); !exists {
				return nil
			}
		}
		return func() {
			a.openChatFileLink(termID, cv, abs, line)
		}
	}
}

// chatMarkdownCodeFileLinkFor 识别反引号中的本机真实文件与目录路径（覆盖纯路径与命令内嵌路径如 go vet ./internal/app/...），
// 命中目录时在返回路径末尾补 "/" 以便渲染文件夹图标；远端主机不发起额外 stat RPC。
func (a *app) chatMarkdownCodeFileLinkFor(termID string, cv *sessionCardView) func(string) (string, func()) {
	if a.remoteHost() {
		return nil
	}
	return func(raw string) (string, func()) {
		if !looksLikeChatCodeFilePath(raw) {
			return "", nil
		}
		relOrAbs, line, ok := parseChatFileLinkTarget(raw)
		if !ok {
			return "", nil
		}
		abs := a.resolveChatFilePathFor(termID, cv, relOrAbs)
		if abs == "" {
			return "", nil
		}
		exists, isDir := a.localChatPathInfo(abs)
		if !exists {
			return "", nil
		}
		iconPath := abs
		if isDir && !strings.HasSuffix(iconPath, "/") {
			iconPath += "/"
		}
		return iconPath, func() {
			a.openChatFileLink(termID, cv, abs, line)
		}
	}
}

func (a *app) chatMarkdownPathIsDirFor(termID string, cv *sessionCardView) func(string) bool {
	if a.remoteHost() {
		return nil
	}
	return func(target string) bool {
		relOrAbs, _, ok := parseChatFileLinkTarget(target)
		if !ok {
			return false
		}
		abs := a.resolveChatFilePathFor(termID, cv, relOrAbs)
		if abs == "" {
			return false
		}
		_, isDir := a.localChatPathInfo(abs)
		return isDir
	}
}

func (a *app) historyMarkdownFileLink(d *historyDetail) func(string) func() {
	if d == nil {
		return nil
	}
	cv := d.chatView
	if cv == nil {
		cv = &sessionCardView{historyDetail: d}
	}
	return a.chatMarkdownFileLinkFor("", cv)
}

func (a *app) historyMarkdownCodeFileLink(d *historyDetail) func(string) (string, func()) {
	if d == nil {
		return nil
	}
	cv := d.chatView
	if cv == nil {
		cv = &sessionCardView{historyDetail: d}
	}
	return a.chatMarkdownCodeFileLinkFor("", cv)
}

// chatMarkdownTaskLinkFor 返回独立的 k_[0-9a-f]{8} 任务号跳转回调，
// 不绑定在 codeFileLink 上，确保连接远端主机（a.remoteHost()）时仍可点击跳转。
func (a *app) chatMarkdownTaskLinkFor(termID string, cv *sessionCardView) func(string) func() {
	if a == nil {
		return nil
	}
	return chatTaskLinkFrom(a.task, func(taskID string) {
		a.openChatTaskByID(termID, cv, taskID)
	})
}

func (a *app) historyMarkdownTaskLink(d *historyDetail) func(string) func() {
	if a == nil {
		return nil
	}
	var cv *sessionCardView
	if d != nil {
		cv = d.chatView
		if cv == nil {
			cv = &sessionCardView{historyDetail: d}
		}
	}
	return a.chatMarkdownTaskLinkFor("", cv)
}

// chatTaskShowDetail 兼容当前后端与后续阶段 2A 补齐的 task.show 响应字段；
// NativeSessionID 与 TranscriptPath 缺省时优雅降级按 Report 打开报告预览或给出提示。
type chatTaskShowDetail struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Agent           string `json:"agent"`
	Worker          string `json:"worker"`
	WorkspaceID     string `json:"workspaceId"`
	Status          string `json:"status"`
	Summary         string `json:"summary"`
	Report          string `json:"report"`
	NativeSessionID string `json:"nativeSessionId"`
	TranscriptPath  string `json:"transcriptPath"`
	Terminal        *struct {
		ID         string      `json:"id"`
		Running    bool        `json:"running"`
		AgentState *agentState `json:"agentState"`
	} `json:"terminal"`
}

// chatTaskOpenOptions 参数化任务号点击跳转的 RPC 调用与本机文件系统判断，
// 让活跃会话/历史会话与后续阶段 3/4 机器人本机路由（windowOwner().discussionRequest()）共用同一执行器且互不串线。
type chatTaskOpenOptions struct {
	TermID  string
	Card    *sessionCardView
	LocalFS bool
	Invoke  func(ctx context.Context, method string, params, out any) error
	Update  func(fn func())
}

// openChatTaskByID 点击正文任务芯片或后台任务树中的 worker 项时执行跳转：
// worker 终端存活时直达该终端；已结束时异步调用一次 task.show，优先打开报告，其次定位历史会话详情。
func (a *app) openChatTaskByID(termID string, cv *sessionCardView, taskID string) {
	if a == nil || taskID == "" {
		return
	}
	r := a.request()
	a.openChatTaskWith(taskID, chatTaskOpenOptions{
		TermID:  termID,
		Card:    cv,
		LocalFS: !a.remoteHost(),
		Invoke:  r.invoke,
		Update:  r.update,
	})
}

func (a *app) openChatTaskWith(taskID string, opts chatTaskOpenOptions) {
	if a == nil || taskID == "" {
		return
	}
	if ti := a.task(taskID); ti != nil && ti.Worker != "" {
		if w, term := a.findTerminal(ti.Worker); w != nil && term != nil && term.Running {
			a.openTerminal(w.ID, term.ID)
			a.markDirty()
			return
		}
	}
	if opts.Invoke == nil || opts.Update == nil {
		return
	}
	a.taskOpenSeq++
	seq := a.taskOpenSeq
	originSelected := a.selected
	wsPaths := make(map[string]string, len(a.workspaces))
	for i := range a.workspaces {
		if a.workspaces[i].ID != "" && a.workspaces[i].Path != "" {
			wsPaths[a.workspaces[i].ID] = a.workspaces[i].Path
		}
	}
	termDir := ""
	if opts.TermID != "" {
		if w, term := a.findTerminal(opts.TermID); term != nil && term.Dir != "" {
			termDir = term.Dir
		} else if w != nil && w.Path != "" {
			termDir = w.Path
		}
	}
	if termDir == "" && opts.Card != nil && opts.Card.historyDetail != nil {
		termDir = opts.Card.historyDetail.Session.Cwd
	}

	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		defer cancel()
		var detail chatTaskShowDetail
		err := opts.Invoke(ctx, "task.show", map[string]any{"task": taskID}, &detail)
		remoteReportExists := true
		if err == nil && !opts.LocalFS {
			if report := strings.TrimSpace(detail.Report); report != "" {
				absReport := report
				if !filepath.IsAbs(absReport) {
					if base := wsPaths[detail.WorkspaceID]; base != "" {
						absReport = filepath.Clean(filepath.Join(base, absReport))
					} else if termDir != "" {
						absReport = filepath.Clean(filepath.Join(termDir, absReport))
					}
				} else {
					absReport = filepath.Clean(absReport)
				}
				if filepath.IsAbs(absReport) {
					var stats []rpc.FileStatResult
					statErr := opts.Invoke(ctx, "files.stat", rpc.FilePathsParams{Paths: []string{absReport}}, &stats)
					if statErr == nil {
						if len(stats) == 0 || stats[0].Error != nil || stats[0].Stamp.Mode.IsDir() {
							remoteReportExists = false
						}
					} else {
						var re *rpc.Error
						// 目标主机明确不支持 files.stat 时保持兼容放行；其余错误（不存在/无权限）回退到历史会话。
						if !(errors.As(statErr, &re) && re.Code == rpc.CodeUnknown) {
							remoteReportExists = false
						}
					}
				}
			}
		}
		opts.Update(func() {
			if seq != a.taskOpenSeq || a.selected != originSelected {
				return
			}
			if err != nil {
				a.err = errtext.Text(err)
				return
			}
			a.openChatTaskShowDetailWith(opts, taskID, detail, remoteReportExists)
		})
	}()
}

func (a *app) openChatTaskShowDetail(termID string, cv *sessionCardView, taskID string, detail chatTaskShowDetail) {
	a.openChatTaskShowDetailWith(chatTaskOpenOptions{
		TermID:  termID,
		Card:    cv,
		LocalFS: !a.remoteHost(),
	}, taskID, detail, true)
}

func (a *app) openChatTaskShowDetailWith(opts chatTaskOpenOptions, taskID string, detail chatTaskShowDetail, remoteReportExists bool) {
	termID := opts.TermID
	cv := opts.Card
	if detail.Worker != "" {
		if w, term := a.findTerminal(detail.Worker); w != nil && term != nil && term.Running {
			a.openTerminal(w.ID, term.ID)
			a.markDirty()
			return
		}
	}
	if report := strings.TrimSpace(detail.Report); report != "" {
		absReport := report
		if !filepath.IsAbs(absReport) {
			if w := a.workspace(detail.WorkspaceID); w != nil && w.Path != "" {
				absReport = filepath.Clean(filepath.Join(w.Path, absReport))
			} else if resolved := a.resolveChatFilePathFor(termID, cv, absReport); resolved != "" {
				absReport = resolved
			}
		} else {
			absReport = filepath.Clean(absReport)
		}
		if opts.LocalFS {
			if fi, err := os.Stat(absReport); err == nil && !fi.IsDir() {
				a.openChatFileTab(termID, cv, absReport, 0)
				return
			}
		} else if remoteReportExists {
			// 远端 --worktree 子任务常把报告写回主仓 $POSSE_NOTES，必须按 relInside 依次匹配真正包含该报告的工作区，不因首个工作区非空而短路。
			termW, _ := a.findTerminal(termID)
			var targetW *workspace
			for _, cand := range []*workspace{
				a.workspace(detail.WorkspaceID),
				termW,
				a.workspaceContainingPath(absReport),
			} {
				if cand != nil && cand.Path != "" {
					if _, ok := relInside(cand.Path, absReport); ok {
						targetW = cand
						break
					}
				}
			}
			if targetW != nil {
				sourceKey := ""
				if termW != nil && termW.ID == targetW.ID {
					sourceKey = termID
				}
				if a.selected != targetW.ID {
					a.focusWorkspaceSurface(targetW)
				}
				a.openFileFrom(targetW, absReport, 0, [2]int{}, sourceKey)
				a.markDirty()
				return
			}
		}
	}
	sid := strings.TrimSpace(detail.NativeSessionID)
	tpath := strings.TrimSpace(detail.TranscriptPath)
	if sid == "" && detail.Terminal != nil && detail.Terminal.AgentState != nil {
		sid = strings.TrimSpace(detail.Terminal.AgentState.SessionID)
	}
	if tpath == "" && detail.Terminal != nil && detail.Terminal.AgentState != nil {
		tpath = strings.TrimSpace(detail.Terminal.AgentState.TranscriptPath)
	}
	if sid != "" || tpath != "" {
		sess := history.Session{
			Agent: detail.Agent,
			ID:    sid,
			Path:  tpath,
			Title: detail.Title,
		}
		// 当前位于全局历史看板时直接板内打开，避免静默往后台工作区插标签而界面停在原地。
		if a.selected == historyBoardID {
			a.openSessionInHistoryBoard(sess, -1)
			a.markDirty()
			return
		}
		w, _ := a.findTerminal(termID)
		if w == nil {
			w = a.workspace(a.selected)
		}
		if w == nil {
			w = a.workspace(detail.WorkspaceID)
		}
		if w != nil {
			keepInDisc := false
			if roomKey := a.activeDiscKey(); roomKey != "" {
				var discWS *workspace
				if st := a.disc.tabStates[roomKey]; st != nil {
					if sub, ok := a.activeDiscSubTab(st); ok && sub.wsID != "" {
						discWS = a.workspace(sub.wsID)
					}
				}
				if discWS == nil {
					discWS = a.discWorkspaceObj(a.discDetailFor(roomKey))
				}
				keepInDisc = discWS != nil && discWS.ID == w.ID
			}
			if !keepInDisc && a.selected != w.ID {
				a.focusWorkspaceSurface(w)
			}
			a.openHistoryTab(w, sess, nil, "", true)
			a.markDirty()
			return
		}
		a.openSessionInHistoryBoard(sess, -1)
		a.markDirty()
		return
	}
	if detail.Worker != "" {
		if w, term := a.findTerminal(detail.Worker); w != nil && term != nil && !term.Lost {
			a.openTerminal(w.ID, term.ID)
			a.markDirty()
			return
		}
	}
	a.err = appL().ChatTaskNoReportOrSession(taskID)
}

// --- Composer 发送历史（↑/↓ 按光标行边界回溯已发提示词，不干扰多行光标移动与斜杠菜单）

var chatCRLFReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")

func (cv *sessionCardView) recordChatHistory(prompt string) {
	if cv == nil {
		return
	}
	p := strings.TrimSpace(chatCRLFReplacer.Replace(prompt))
	if p == "" {
		return
	}
	hist := cv.comp.history
	if len(hist) > 0 && hist[len(hist)-1] == p {
		cv.comp.histIdx = -1
		cv.comp.histSavedDraft = ""
		return
	}
	hist = append(hist, p)
	if len(hist) > maxChatInputHistory {
		hist = slices.Clone(hist[len(hist)-maxChatInputHistory:])
	}
	cv.comp.history = hist
	cv.comp.histIdx = -1
	cv.comp.histSavedDraft = ""
}

func runeSliceBefore(s string, runeOff int) string {
	if runeOff <= 0 {
		return ""
	}
	i := 0
	for bytePos := range s {
		if i == runeOff {
			return s[:bytePos]
		}
		i++
	}
	return s
}

func runeSliceAfter(s string, runeOff int) string {
	if runeOff <= 0 {
		return s
	}
	i := 0
	for bytePos := range s {
		if i == runeOff {
			return s[bytePos:]
		}
		i++
	}
	return ""
}

func (cv *sessionCardView) stepChatHistory(k ui.TextKey, dir int) bool {
	if cv == nil || len(cv.comp.history) == 0 {
		return false
	}
	txt := k.Text()
	start, end := k.Selection()
	if start != end {
		return false
	}
	if dir < 0 {
		// 光标不在首行时放行给多行光标上移。
		if strings.Contains(runeSliceBefore(txt, start), "\n") {
			return false
		}
		if cv.comp.histIdx < 0 {
			// 未进入历史态时，仅空草稿或单行草稿允许向上翻历史（并保存当前未发草稿供 ↓ 恢复）。
			if strings.Contains(txt, "\n") {
				return false
			}
			cv.comp.histSavedDraft = txt
			cv.comp.histIdx = len(cv.comp.history) - 1
		} else if cv.comp.histIdx > 0 {
			cv.comp.histIdx--
		}
		next := cv.comp.history[cv.comp.histIdx]
		cv.comp.text = next
		cv.comp.slashSkipText = next
		k.Replace(0, utf8.RuneCountInString(txt), next)
		return true
	}
	if cv.comp.histIdx < 0 {
		return false
	}
	// 光标不在末行时放行给多行光标下移。
	if strings.Contains(runeSliceAfter(txt, end), "\n") {
		return false
	}
	var next string
	if cv.comp.histIdx < len(cv.comp.history)-1 {
		cv.comp.histIdx++
		next = cv.comp.history[cv.comp.histIdx]
	} else {
		cv.comp.histIdx = -1
		next = cv.comp.histSavedDraft
		cv.comp.histSavedDraft = ""
	}
	cv.comp.text = next
	cv.comp.slashSkipText = next
	k.Replace(0, utf8.RuneCountInString(txt), next)
	return true
}
