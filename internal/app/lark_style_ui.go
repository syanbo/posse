package app

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/store"
	"posse/locales"
)

// larkStyleUIState 保存三期口吻骨架初始化、SHA-256 校验安装 stop-slop 与隐私确认采样学习弹窗的纯内存态。
type larkStyleUIState struct {
	creatingSkeleton bool
	skeletonErr      string

	installingChecker bool
	installErr        string
	installDoneVer    string

	learnOpen     bool
	learnGen      uint64
	learnBotID    string
	learnBotName  string
	learnRoleID   string
	learnLoading  bool
	learnErr      string
	learnCopied   bool
	learnResult   lark.StyleSampleResult
	learnSelected map[string]bool
	learnScroll   *ui.ScrollState
	learnRev      *ui.Signal[uint64]
}

func (su *larkStyleUIState) learnSig() *ui.Signal[uint64] {
	if su.learnRev == nil {
		su.learnRev = ui.NewSignal(uint64(1))
	}
	return su.learnRev
}

func (a *app) markLarkStyleLearnDirty() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.lark.styleUI.learnSig().Update(func(n uint64) uint64 { return n + 1 })
}

func (a *app) openLarkStyleFile(stylePath string) {
	if strings.TrimSpace(stylePath) == "" {
		return
	}
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	if owner.views != nil && (owner.views.active.Load() != owner || owner.views.target != owner) {
		if owner.host != nil {
			owner.host.prepareLocalReturn()
		}
		owner.views.activate(localHostID)
		owner.wakePoll()
	}
	owner.openPreviewFile(stylePath, 0, [2]int{})
	if owner.win != nil {
		owner.win.Show()
		owner.win.Focus()
	}
}

func (a *app) initLarkStyleSkeleton(m locales.Messages) {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	su := &owner.lark.styleUI
	if su.creatingSkeleton {
		return
	}
	su.creatingSkeleton = true
	su.skeletonErr = ""
	owner.markDirty()
	owner.markRolesDirty()
	content := m.LarkSetupStyleSkeletonContent()

	go func() {
		var st lark.StyleStatus
		var err error
		if owner.c != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			var out struct {
				Status lark.StyleStatus `json:"status"`
			}
			err = owner.c.Call(ctx, "lark.style.initSkeleton", map[string]any{"content": content}, &out)
			cancel()
			st = out.Status
		} else {
			var p string
			p, _, err = lark.EnsureStyleProfileSkeleton("", content)
			if err == nil {
				st = lark.InspectStyleStatus(p)
			}
		}
		owner.update(func() {
			s := &owner.lark.styleUI
			s.creatingSkeleton = false
			if err != nil {
				s.skeletonErr = errtext.Text(err)
			} else {
				s.skeletonErr = ""
				owner.lark.styleStatus = st
				owner.lark.styleLoadedAt = time.Now()
			}
			owner.markDirty()
			owner.markRolesDirty()
		})
	}()
}

func (a *app) installLarkStopSlop() {
	owner := a.windowOwner()
	if owner == nil || owner.c == nil || owner.lark.styleUI.installingChecker {
		return
	}
	su := &owner.lark.styleUI
	su.installingChecker = true
	su.installErr = ""
	su.installDoneVer = ""
	owner.markDirty()
	owner.markRolesDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
		var out lark.InstallStopSlopResult
		err := owner.c.Call(ctx, "lark.style.installStopSlop", map[string]any{}, &out)
		cancel()
		owner.update(func() {
			s := &owner.lark.styleUI
			s.installingChecker = false
			if err != nil {
				s.installErr = errtext.Text(err)
			} else {
				s.installErr = ""
				s.installDoneVer = cmp.Or(out.Version, out.Tag)
				owner.lark.styleStatus = out.Status
				owner.lark.styleLoadedAt = time.Now()
			}
			owner.markDirty()
			owner.markRolesDirty()
		})
	}()
}

func (a *app) openLarkStyleLearn(bot lark.BotConfig) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	su := &owner.lark.styleUI
	su.learnGen++
	su.learnOpen = true
	su.learnBotID = bot.ID
	su.learnBotName = cmp.Or(bot.Name, bot.Profile)
	su.learnErr = ""
	su.learnCopied = false
	su.learnResult = lark.StyleSampleResult{}
	su.learnSelected = map[string]bool{}
	su.learnScroll = ui.NewScrollState()

	// 优先默认选中该连接首个已绑定会话的本地角色，其次回落到首个可用全局角色。
	su.learnRoleID = ""
	for _, ch := range bot.Chats {
		if ch.TargetBotID != "" && owner.findGlobalRole(ch.TargetBotID) != nil {
			su.learnRoleID = ch.TargetBotID
			break
		}
	}
	if su.learnRoleID == "" && len(owner.roles.list) > 0 {
		su.learnRoleID = owner.roles.list[0].ID
	}
	owner.markLarkStyleLearnDirty()
	owner.fetchLarkStyleSamples()
}

func (a *app) closeLarkStyleLearn() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	su := &owner.lark.styleUI
	su.learnOpen = false
	su.learnLoading = false
	su.learnErr = ""
	su.learnCopied = false
	su.learnResult = lark.StyleSampleResult{}
	su.learnSelected = nil
	owner.markLarkStyleLearnDirty()
}

func (a *app) fetchLarkStyleSamples() {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil {
		return
	}
	su := &owner.lark.styleUI
	if su.learnLoading || strings.TrimSpace(su.learnBotID) == "" {
		return
	}
	su.learnLoading = true
	su.learnErr = ""
	su.learnCopied = false
	botID := su.learnBotID
	gen := su.learnGen
	owner.markLarkStyleLearnDirty()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		var out lark.StyleSampleResult
		err := owner.c.Call(ctx, "lark.style.sample", lark.StyleSampleParams{
			BotID: botID,
			Limit: 12,
		}, &out)
		cancel()
		owner.update(func() {
			s := &owner.lark.styleUI
			if s.learnGen != gen || !s.learnOpen {
				return
			}
			s.learnLoading = false
			if err != nil {
				s.learnErr = errtext.Text(err)
				owner.markLarkStyleLearnDirty()
				return
			}
			s.learnErr = ""
			s.learnResult = out
			s.learnSelected = make(map[string]bool, len(out.Samples))
			for _, item := range out.Samples {
				s.learnSelected[item.ID] = true
			}
			if s.learnScroll != nil && s.learnScroll.PeekY() > 0 {
				s.learnScroll.ScrollTo(0, 0)
			}
			owner.markLarkStyleLearnDirty()
		})
	}()
}

func (a *app) selectedLarkStyleSamples() []lark.StyleSamplePair {
	su := &a.lark.styleUI
	out := make([]lark.StyleSamplePair, 0, len(su.learnResult.Samples))
	for _, s := range su.learnResult.Samples {
		if su.learnSelected == nil || su.learnSelected[s.ID] {
			out = append(out, s)
		}
	}
	return out
}

func (a *app) startLarkStyleLearnChat(prompt string) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || strings.TrimSpace(prompt) == "" {
		return
	}
	roleID := strings.TrimSpace(owner.lark.styleUI.learnRoleID)
	if roleID == "" {
		return
	}
	owner.closeLarkStyleLearn()
	// 打开指定角色的新 1:1 直聊并仅预填草稿框（不自动发送），让用户作最后一眼隐私确认再按回车发送。
	owner.callBotChatOpen("style-learn:"+roleID, "bot.chat.create", map[string]string{"id": roleID}, func(o *app, discKey string) {
		if o.disc.drafts == nil {
			o.disc.drafts = map[string]discDraft{}
		}
		dr := o.disc.drafts[discKey]
		dr.text = prompt
		o.disc.drafts[discKey] = dr
		if o.disc.sel == discKey {
			o.disc.discDraft.text = prompt
		}
		o.disc.focusInput = discKey
	})
}

// renderLarkStyleStatusBody 在「设置 → 个人资料」与「角色管理 → 飞书个人详情页」共用同一套口吻与 stop-slop 卡片内容。
// bot 为 nil 表示设置页全局视图；非 nil 且为个人模式时额外展示「从本人发言学习口吻」入口。
func (a *app) renderLarkStyleStatusBody(m locales.Messages, p palette, bot *lark.BotConfig) {
	owner := a.windowOwner()
	if owner == nil {
		return
	}
	if owner.lark.styleLoadedAt.IsZero() && !owner.lark.styleLoading {
		owner.loadLarkStyleStatus()
	}
	st := owner.lark.styleStatus
	su := &owner.lark.styleUI

	// 1. 个人口吻文件行（与下方两行统一左标签 + 右徽章对齐，路径折为柔和次行）
	ui.Column().Style(style.Gap(2)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(m.SettingsStyleFileLabel()).Style(style.FontSize(fsBody), style.NoShrink(true))
			ui.Spacer()
			if st.StyleExists {
				rolesSoftBadge(m.SettingsStyleFileReady(strconv.Itoa(st.RuleCount)), p.sage)
			} else {
				mutedText(m.SettingsStyleFileMissing())
			}
		})
		if st.StylePath != "" {
			smallText(st.StylePath, p.faint, style.Font(monoFont), style.SingleLine(true))
		}
	})

	// 2. stop-slop 确定性检测器行
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(m.SettingsStyleCheckerLabel()).Style(style.FontSize(fsBody), style.NoShrink(true))
		ui.Spacer()
		if st.StopSlopReady {
			rolesSoftBadge(cmp.Or(st.StopSlopVersion, m.LarkSetupReadyBadge()), p.sage)
		} else {
			mutedText(m.SettingsStyleCheckerMissing())
		}
	})

	// 3. stop-slop-zh 技能行
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(m.SettingsStyleSkillLabel()).Style(style.FontSize(fsBody), style.NoShrink(true))
		ui.Spacer()
		if st.SkillReady {
			rolesSoftBadge(m.SettingsStyleSkillReady(), p.sage)
		} else {
			mutedText(m.SettingsStyleSkillMissing())
		}
	})
	if !st.SkillReady {
		cmd := cmp.Or(st.SkillInstallCmd, lark.StopSlopSkillInstallCmd)
		ui.Row().Style(style.Padding(6, 8), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
			smallText(cmd, style.Palette.Text, style.Font(monoFont), style.Grow(1), style.Shrink(1), style.SingleLine(true))
			pressable(compactButton(m.LarkSetupCopyCmd())).OnClick(func() {
				writeTextClipboard(cmd)
			})
		})
	}

	if su.installDoneVer != "" {
		smallText(m.SettingsStyleInstallDone(su.installDoneVer), p.sage)
	}
	if su.installErr != "" {
		smallText(su.installErr, style.Palette.Danger)
	}
	if su.skeletonErr != "" {
		smallText(su.skeletonErr, style.Palette.Danger)
	}

	// 4. 操作栏
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
		if bot != nil && bot.IsUserMode() {
			b := *bot
			pressable(compactButton(m.LarkStyleLearnButton())).Key("rw-lark-style-learn-" + b.ID).OnClick(func() {
				owner.openLarkStyleLearn(b)
			})
		}
		if !st.StopSlopReady && owner.c != nil {
			lbl := m.SettingsStyleInstallChecker()
			if su.installingChecker {
				lbl = m.SettingsStyleInstallingChecker()
			}
			pressable(compactButton(lbl)).Key("style-install-stop-slop").Disabled(su.installingChecker).OnClick(func() {
				owner.installLarkStopSlop()
			})
		}
		ui.Spacer()
		pressable(compactButton(m.SettingsStyleRefresh())).OnClick(func() {
			owner.loadLarkStyleStatus()
			owner.markDirty()
			owner.markRolesDirty()
		})
		if st.StyleExists && st.StylePath != "" {
			stylePath := st.StylePath
			pressable(compactButton(m.SettingsStyleOpenFile())).OnClick(func() {
				owner.openLarkStyleFile(stylePath)
			})
		} else {
			pressable(compactButton(m.SettingsStyleCreateSkeleton())).Disabled(su.creatingSkeleton).OnClick(func() {
				owner.initLarkStyleSkeleton(m)
			})
		}
	})
}

var larkStyleFadeTransition = ui.Animate(&ui.Transition{
	Animation: hover,
	Opacity:   true,
})

func larkStyleSamplesHash(res lark.StyleSampleResult) uint64 {
	h := fnv.New64a()
	var buf [32]byte
	writeInt := func(n int) {
		b := strconv.AppendInt(buf[:0], int64(n), 10)
		_, _ = h.Write(b)
		_, _ = h.Write([]byte{0})
	}
	writeStr := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	writeInt(len(res.Samples))
	writeInt(res.ScannedChats)
	writeInt(res.ExcludedProxyCount)
	writeStr(res.StylePath)
	for _, s := range res.Samples {
		writeStr(s.ID)
		writeStr(s.Scene)
		writeStr(s.PeerText)
		writeStr(s.MyReply)
	}
	return h.Sum64()
}

func larkStyleRolesHash(roles []store.Bot) uint64 {
	h := fnv.New64a()
	var buf [32]byte
	_, _ = h.Write(strconv.AppendInt(buf[:0], int64(len(roles)), 10))
	_, _ = h.Write([]byte{0})
	for _, r := range roles {
		_, _ = h.Write([]byte(r.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(r.Name))
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64()
}

// larkStyleLearnDialog 渲染三期「从本人发言采样学习口吻」隐私确认弹窗（挂在机器人管理窗顶层）。
func (a *app) larkStyleLearnDialog() {
	owner := a.rolesOwner()
	openSig := ui.NewSignal(owner.lark.styleUI.learnOpen)
	ui.Watch(func() [2]uint64 {
		return [2]uint64{owner.sigs.rolesSig().Get(), owner.lark.styleUI.learnSig().Get()}
	}, func(_, _ [2]uint64) {
		on := owner.lark.styleUI.learnOpen
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	anchoredDialog(openSig, 0.08, func(panel ui.Element) {
		panel.Key("lark-style-learn-dialog")
		c := ui.Current()
		dialogMotion := ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Spring: ui.SpringOptions{Duration: 240 * time.Millisecond, Bounce: 0.12}},
			ExitDuration: 140 * time.Millisecond,
			Opacity:      true,
			Pose:         true,
		})
		panel.Style(
			style.Dynamic(func() style.Attr {
				// 弹窗宽高仅由窗口尺寸决定，避免采样加载、重采、空态与报错切换时面板高度突变抖动。
				win := c.Size().Get()
				w := min(sz(620), max(win.Width-48, sz(440)))
				top := max(float32(20), min(win.Height*0.08, float32(92)))
				availH := max(sz(240), win.Height-top-24)
				h := min(sz(660), availH)
				return style.Of(style.Width(w), style.Height(h))
			}),
			style.MaxWidth(sz(640)),
			dialogMotion,
			style.Enter(style.Of(style.Opacity(0), style.Scale(0.95), style.Translate(0, 10))),
			style.Exit(style.Of(style.Opacity(0), style.Scale(0.96), style.Translate(0, 6))),
		)
		ui.Watch(openSig.Get, func(on, prev bool) {
			if prev && !on && owner.lark.styleUI.learnOpen {
				owner.closeLarkStyleLearn()
			}
		})
		// 关闭播放退场动画期间冻结内容修订号，防止清状态导致退场瞬间闪空。
		stateRev := ui.NewSignal(uint64(0))
		ui.Watch(func() [2]uint64 {
			return [2]uint64{owner.sigs.rolesSig().Get(), owner.lark.styleUI.learnSig().Get()}
		}, func(_, _ [2]uint64) {
			if owner.lark.styleUI.learnOpen {
				stateRev.Set(stateRev.Peek() + 1)
			}
		})
		type chromeKey struct {
			botName string
			theme   *ui.Theme
			locale  string
		}
		ui.DynamicOn(func() chromeKey {
			stateRev.Get()
			return chromeKey{
				botName: owner.lark.styleUI.learnBotName,
				theme:   curTheme(),
				locale:  c.Locale(),
			}
		}, func(_ chromeKey) {
			owner.larkStyleLearnBody(stateRev)
		})
	})
}

func (a *app) larkStyleLearnBody(stateRev *ui.Signal[uint64]) {
	t, p := curPalette()
	m := L()
	su := &a.lark.styleUI
	if su.learnScroll == nil {
		su.learnScroll = ui.NewScrollState()
	}

	// 1. 顶部标题栏（固定高度，右上角关闭图标按钮）
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		titleText(m.LarkStyleLearnTitle(), fsTitle)
		if su.learnBotName != "" {
			rolesSoftBadge(su.learnBotName, p.sky)
		}
		ui.Spacer()
		iconButton(iconClose, m.CommonClose()).Key("lark-style-learn-close").Role(ui.RoleButton).OnClick(func() {
			a.closeLarkStyleLearn()
		})
	})

	// 2. 隐私说明（固定不压缩）
	ui.Box().Style(style.NoShrink(true)).Children(func() {
		rolesAlertBox(p.sky, m.LarkStyleLearnPrivacyNotice())
	})

	// 3. 状态统计与重新采样工具条（常驻占位，加载/重采/空态不消失不位移）
	ui.Row().Style(style.Height(sz(28)), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Text(func() string {
			stateRev.Get()
			if su.learnLoading {
				if len(su.learnResult.Samples) > 0 {
					return m.LarkStyleLearnSampling()
				}
				return ""
			}
			if len(su.learnResult.Samples) == 0 {
				return ""
			}
			return m.LarkStyleLearnStats(
				strconv.Itoa(len(su.learnResult.Samples)),
				strconv.Itoa(su.learnResult.ScannedChats),
				strconv.Itoa(su.learnResult.ExcludedProxyCount),
			)
		}).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.Grow(1), style.Shrink(1), style.SingleLine(true))
		pressable(textButton(m.LarkStyleLearnResample())).Key("lark-style-learn-resample").Disabled(func() bool {
			stateRev.Get()
			return su.learnLoading
		}).OnClick(func() {
			a.fetchLarkStyleSamples()
		})
	})

	// 4. 固定视口内容区（加载/重采/空态/错误/样本列表共享同一剩余高度，彻底消除高度抖动）
	type viewportKey struct {
		gen          uint64
		samplesHash  uint64
		hasSamples   bool
		loadingEmpty bool
		errText      string
	}
	ui.Column().Key("lark-style-learn-viewport").Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Gap(8)).Children(func() {
		ui.DynamicOn(func() viewportKey {
			stateRev.Get()
			hasSamples := len(su.learnResult.Samples) > 0
			return viewportKey{
				gen:          su.learnGen,
				samplesHash:  larkStyleSamplesHash(su.learnResult),
				hasSamples:   hasSamples,
				loadingEmpty: su.learnLoading && !hasSamples,
				errText:      su.learnErr,
			}
		}, func(k viewportKey) {
			if k.errText != "" {
				ui.Box().Style(style.NoShrink(true)).Children(func() {
					rolesAlertBox(style.Palette.Danger, k.errText)
				})
			}
			if k.hasSamples {
				// 滚动区向两边扩到弹窗内边距里，内容再缩回来：滚动条贴弹窗右边缘，不压样本卡片边框；上下留 2px 防聚焦框被裁。
				ui.ScrollView().Key(fmt.Sprint("lark-style-samples-", k.gen)).TrackScroll(su.learnScroll).Style(
					style.Grow(1),
					style.Basis(0),
					style.MinHeight(0),
					style.Margin(0, -dialogPad),
					style.Opacity(func() float32 {
						stateRev.Get()
						if su.learnLoading {
							return 0.55
						}
						return 1
					}),
					larkStyleFadeTransition,
				).Children(func() {
					ui.Column().Style(style.Gap(8), style.Padding(2, dialogPad)).Children(func() {
						for _, item := range su.learnResult.Samples {
							sample := item
							isChecked := func() bool {
								stateRev.Get()
								return su.learnSelected == nil || su.learnSelected[sample.ID]
							}
							card := ui.Row().Key("lark-style-sample-"+sample.ID).Style(
								style.Padding(8, 12), style.Gap(8), style.Radius(rControl),
								style.BorderWidth(hairline),
								style.Align(style.Start),
								style.Dynamic(func() style.Attr {
									if isChecked() {
										return style.Of(style.Background(p.tint), style.BorderColor(style.Palette.Accent))
									}
									return style.Of(style.Background(p.fill), style.Hover(style.Background(p.fillHi)), style.BorderColor(style.Transparent))
								}),
								hoverColorTransition,
							).Role(ui.RoleCheckBox).Checked(isChecked).Focusable()
							card.Children(func() {
								dot := sz(12)
								ui.Box().Style(
									style.Width(dot), style.Height(dot), style.Radius(rSmall),
									style.Background(func() style.Color {
										if isChecked() {
											return style.Palette.Accent
										}
										return p.faint
									}),
									hoverColorTransition,
									style.NoShrink(true), style.Margin(4, 0, 0, 0),
								)
								ui.Column().Style(style.Gap(4), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
									ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
										if sample.Scene == "p2p" {
											rolesSoftBadge(m.LarkChatTypeP2P(), p.sky)
										} else {
											rolesSoftBadge(m.LarkChatTypeGroup(), style.Palette.TextMuted)
										}
									})
									if sample.PeerText != "" {
										mutedText(m.LarkStyleLearnPeerPrefix(sample.PeerText), style.MaxLines(2))
									}
									bodyText(m.LarkStyleLearnMePrefix(sample.MyReply), style.MaxLines(3))
								})
							})
							card.OnClick(func() {
								if su.learnLoading {
									return
								}
								if su.learnSelected == nil {
									su.learnSelected = make(map[string]bool, len(su.learnResult.Samples))
									for _, s := range su.learnResult.Samples {
										su.learnSelected[s.ID] = true
									}
								}
								su.learnSelected[sample.ID] = !su.learnSelected[sample.ID]
								su.learnCopied = false
								a.markLarkStyleLearnDirty()
							})
						}
					})
				})
				return
			}
			if k.loadingEmpty {
				ui.Column().Key("lark-style-loading-box").Style(
					style.Grow(1), style.Basis(0), style.MinHeight(0),
					style.Radius(rControl), style.Background(p.fill),
					style.Align(style.Center), style.Justify(style.Center), style.Padding(20),
				).Children(func() {
					mutedText(m.LarkStyleLearnSampling())
				})
				return
			}
			if k.errText == "" {
				ui.Column().Key("lark-style-empty-box").Style(
					style.Grow(1), style.Basis(0), style.MinHeight(0),
					style.Radius(rControl), style.Background(p.fill),
					style.Align(style.Center), style.Justify(style.Center), style.Padding(20),
				).Children(func() {
					mutedText(m.LarkStyleLearnEmpty())
				})
			}
		})
	})

	// 5. 目标本地角色选择（常驻挂载，不随加载/空态隐藏导致底部跳动）
	ui.DynamicOn(func() uint64 {
		stateRev.Get()
		return larkStyleRolesHash(a.roles.list)
	}, func(_ uint64) {
		if len(a.roles.list) > 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true), style.NoShrink(true)).Children(func() {
				mutedText(m.LarkStyleLearnTargetRole(), style.NoShrink(true))
				for _, r := range a.roles.list {
					role := r
					isSelected := func() bool {
						stateRev.Get()
						return su.learnRoleID == role.ID
					}
					btn := ui.ButtonBase().Key("lark-style-role-"+role.ID).Style(
						style.Height(sz(24)),
						style.Padding(0, 8),
						style.Radius(rRow),
						style.Dynamic(func() style.Attr {
							if isSelected() {
								return style.Of(
									style.Background(p.tint),
									style.Hover(style.Background(softHover(t, style.Palette.Accent))),
									style.TextColor(style.Palette.Accent),
								)
							}
							return style.Of(
								style.Background(p.fill),
								style.Hover(style.Background(p.fillHi)),
								style.TextColor(style.Palette.Text),
							)
						}),
						hoverColorTransition,
						style.NoShrink(true),
					).Role(ui.RoleRadio).Checked(isSelected).Label(role.Name)
					btn.Children(func() {
						ui.Text(role.Name).Style(
							style.FontSize(fsSmall),
							style.FontWeight(style.Weight(fwMedium)),
							style.Margin(0, 0, 2*cjkLift, 0),
							style.SingleLine(true),
						)
					})
					pressable(btn).OnClick(func() {
						su.learnRoleID = role.ID
						a.markLarkStyleLearnDirty()
					})
				}
			})
		} else {
			mutedText(m.LarkStyleLearnNoRoles(), style.NoShrink(true))
		}
	})

	// 6. 底部操作栏（固定高度，复制按钮锁定最小宽防止文案切换横移）
	copyPromptText := m.LarkStyleLearnCopyPrompt()
	copiedText := m.LarkStyleLearnCopied()
	copyStyle := style.Of(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
	wCopy, _ := measureText(copyPromptText, copyStyle, 0)
	wCopied, _ := measureText(copiedText, copyStyle, 0)
	copyMinW := max(wCopy, wCopied) + 24 + 2

	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		copyBtn := ui.ButtonBase().Key("lark-style-learn-copy").Style(
			style.Height(sz(28)),
			style.MinWidth(copyMinW),
			style.Padding(0, 12),
			style.Radius(rControl),
			style.Justify(style.Center),
			style.Background(p.fill),
			style.Hover(style.Background(p.fillHi)),
			style.Disabled(style.Background(p.fill), style.TextColor(p.faint), style.Opacity(1)),
			hoverColorTransition,
			style.NoShrink(true),
		).Label(func() string {
			stateRev.Get()
			if su.learnCopied {
				return copiedText
			}
			return copyPromptText
		}).Disabled(func() bool {
			stateRev.Get()
			return su.learnLoading || len(a.selectedLarkStyleSamples()) == 0
		})
		copyBtn.Children(func() {
			ui.Text(func() string {
				stateRev.Get()
				if su.learnCopied {
					return copiedText
				}
				return copyPromptText
			}).Style(
				style.FontSize(fsBody),
				style.FontWeight(style.Weight(fwMedium)),
				style.Margin(0, 0, 2*cjkLift, 0),
				style.SingleLine(true),
			)
		})
		pressable(copyBtn).OnClick(func() {
			chosen := a.selectedLarkStyleSamples()
			if len(chosen) == 0 {
				return
			}
			writeTextClipboard(lark.BuildStyleLearningPrompt(su.learnResult.StylePath, chosen))
			su.learnCopied = true
			a.markLarkStyleLearnDirty()
		})
		ui.Spacer()
		pressable(accentButton(m.LarkStyleLearnStart())).Key("lark-style-learn-confirm").Disabled(func() bool {
			stateRev.Get()
			return su.learnLoading || len(a.selectedLarkStyleSamples()) == 0 || strings.TrimSpace(su.learnRoleID) == "" || a.c == nil
		}).OnClick(func() {
			chosen := a.selectedLarkStyleSamples()
			if len(chosen) == 0 {
				return
			}
			a.startLarkStyleLearnChat(lark.BuildStyleLearningPrompt(su.learnResult.StylePath, chosen))
		})
	})
}
