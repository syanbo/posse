package app

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/lark"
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
	owner.markRolesDirty()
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
	owner.markRolesDirty()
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
	owner.markRolesDirty()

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
				owner.markRolesDirty()
				return
			}
			s.learnErr = ""
			s.learnResult = out
			s.learnSelected = make(map[string]bool, len(out.Samples))
			for _, item := range out.Samples {
				s.learnSelected[item.ID] = true
			}
			owner.markRolesDirty()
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
			pressable(textButton(m.LarkSetupCopyCmd())).OnClick(func() {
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
		pressable(textButton(m.SettingsStyleRefresh())).OnClick(func() {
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

// larkStyleLearnDialog 渲染三期「从本人发言采样学习口吻」隐私确认弹窗（挂在机器人管理窗顶层）。
func (a *app) larkStyleLearnDialog() {
	owner := a.rolesOwner()
	su := &owner.lark.styleUI
	openSig := ui.NewSignal(su.learnOpen)
	ui.Watch(func() bool {
		owner.sigs.rolesSig().Get()
		return su.learnOpen
	}, func(on, _ bool) {
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	anchoredDialog(openSig, 0.08, func(panel ui.Element) {
		panel.Key("lark-style-learn-dialog")
		c := ui.Current()
		panel.Style(
			style.Dynamic(func() style.Attr {
				return style.Width(min(sz(620), max(c.Size().Get().Width-48, sz(440))))
			}),
			style.MaxWidth(sz(640)),
		)
		ui.Watch(openSig.Get, func(on, prev bool) {
			if prev && !on && su.learnOpen {
				owner.closeLarkStyleLearn()
			}
		})
		contentRev := ui.NewSignal(uint64(0))
		ui.Watch(owner.sigs.rolesSig().Get, func(_, _ uint64) {
			if su.learnOpen {
				contentRev.Set(contentRev.Peek() + 1)
			}
		})
		type key struct {
			rev    uint64
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() key {
			return key{rev: contentRev.Get(), theme: curTheme(), locale: c.Locale()}
		}, func(_ key) {
			owner.larkStyleLearnBody()
		})
	})
}

func (a *app) larkStyleLearnBody() {
	c := ui.Current()
	_, p := curPalette()
	m := L()
	su := &a.lark.styleUI
	if su.learnScroll == nil {
		su.learnScroll = ui.NewScrollState()
	}

	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		titleText(m.LarkStyleLearnTitle(), fsTitle)
		if su.learnBotName != "" {
			rolesSoftBadge(su.learnBotName, p.sky)
		}
		ui.Spacer()
		pressable(textButton(m.LarkCancel())).OnClick(func() {
			a.closeLarkStyleLearn()
		})
	})

	rolesAlertBox(p.sky, m.LarkStyleLearnPrivacyNotice())

	if su.learnErr != "" {
		rolesAlertBox(style.Palette.Danger, su.learnErr)
	}

	if su.learnLoading {
		mutedText(m.LarkStyleLearnSampling())
	} else if len(su.learnResult.Samples) == 0 {
		rolesSectionCard(8, func() {
			mutedText(m.LarkStyleLearnEmpty())
			ui.Row().Style(style.Gap(8)).Children(func() {
				pressable(compactButton(m.LarkStyleLearnResample())).OnClick(func() {
					a.fetchLarkStyleSamples()
				})
			})
		})
	} else {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			smallText(m.LarkStyleLearnStats(
				strconv.Itoa(len(su.learnResult.Samples)),
				strconv.Itoa(su.learnResult.ScannedChats),
				strconv.Itoa(su.learnResult.ExcludedProxyCount),
			), p.faint, style.Grow(1), style.Shrink(1))
			pressable(textButton(m.LarkStyleLearnResample())).OnClick(func() {
				a.fetchLarkStyleSamples()
			})
		})

		ui.ScrollView().Key(fmt.Sprint("lark-style-samples-", su.learnGen)).TrackScroll(su.learnScroll).Style(
			style.Shrink(1),
			style.MinHeight(0),
			style.Dynamic(func() style.Attr {
				return style.MaxHeight(max(sz(180), c.Size().Get().Height-sz(360)))
			}),
		).Children(func() {
			ui.Column().Style(style.Gap(8)).Children(func() {
				for _, item := range su.learnResult.Samples {
					sample := item
					checked := su.learnSelected == nil || su.learnSelected[sample.ID]
					bg := p.fill
					border := style.Transparent
					if checked {
						bg = p.tint
						border = style.Palette.Accent
					}
					card := ui.Row().Key("lark-style-sample-"+sample.ID).Style(
						style.Padding(8, 12), style.Gap(8), style.Radius(rControl),
						style.Background(bg), style.BorderWidth(hairline), style.BorderColor(border),
						style.Align(style.Start),
					).Role(ui.RoleCheckBox).Checked(checked).Focusable()
					card.Children(func() {
						boxCol := p.faint
						if checked {
							boxCol = style.Palette.Accent
						}
						dot := sz(12)
						ui.Box().Style(
							style.Width(dot), style.Height(dot), style.Radius(rSmall),
							style.Background(boxCol), style.NoShrink(true), style.Margin(4, 0, 0, 0),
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
						if su.learnSelected == nil {
							su.learnSelected = map[string]bool{}
						}
						su.learnSelected[sample.ID] = !checked
						a.markRolesDirty()
					})
				}
			})
		})

		// 目标本地角色选择（优先默认选中绑定角色，也可直接复制提示词）
		if len(a.roles.list) > 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				mutedText(m.LarkStyleLearnTargetRole(), style.NoShrink(true))
				for _, r := range a.roles.list {
					role := r
					selected := su.learnRoleID == role.ID
					var btn ui.Element
					if selected {
						btn = compactTintButton(role.Name)
					} else {
						btn = compactButton(role.Name)
					}
					pressable(btn).Key("lark-style-role-" + role.ID).OnClick(func() {
						su.learnRoleID = role.ID
						a.markRolesDirty()
					})
				}
			})
		} else {
			mutedText(m.LarkStyleLearnNoRoles())
		}
	}

	chosen := a.selectedLarkStyleSamples()
	prompt := ""
	if len(chosen) > 0 {
		prompt = lark.BuildStyleLearningPrompt(su.learnResult.StylePath, chosen)
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		copyLbl := m.LarkStyleLearnCopyPrompt()
		if su.learnCopied {
			copyLbl = m.LarkStyleLearnCopied()
		}
		pressable(compactButton(copyLbl)).Disabled(len(chosen) == 0).OnClick(func() {
			writeTextClipboard(prompt)
			su.learnCopied = true
			a.markRolesDirty()
		})
		ui.Spacer()
		canStart := len(chosen) > 0 && strings.TrimSpace(su.learnRoleID) != "" && a.c != nil
		pressable(accentButton(m.LarkStyleLearnStart())).Key("lark-style-learn-confirm").Disabled(!canStart).OnClick(func() {
			a.startLarkStyleLearnChat(prompt)
		})
	})
}
