package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/locales"
)

const (
	hostTabOverview = 0
	hostTabMobile   = 1
	hostTabSettings = 2
)

type hostDetailState struct {
	ctx            context.Context
	cancel         context.CancelFunc
	memCancel      context.CancelFunc
	memSeq         uint64
	liveKey        string
	fetchedGen     uint64
	loadingInfo    bool
	loadingMem     bool
	info           *rpc.RemoteInfo
	infoErr        string
	mem            *rpc.DaemonMemoryResult
	memErr         string
	memUnsupported bool
	memExpanded    map[string]bool
	copiedKey      string
	copiedAt       time.Time
}

func (a *app) cancelHostDetails() {
	owner := a.windowOwner()
	if owner.hostDlg.detail.memCancel != nil {
		owner.hostDlg.detail.memCancel()
		owner.hostDlg.detail.memCancel = nil
	}
	if owner.hostDlg.detail.cancel != nil {
		owner.hostDlg.detail.cancel()
		owner.hostDlg.detail.cancel = nil
	}
	owner.hostDlg.detail.ctx = nil
	owner.hostDlg.detail.memSeq++
	owner.cancelHostMobile()
}

func (a *app) hostDialogDirty(d *hostDialogState) bool {
	if d.editing.ID == "" {
		return false
	}
	portStr := ""
	if d.editing.Port != 0 {
		portStr = strconv.Itoa(d.editing.Port)
	}
	return strings.TrimSpace(d.target) != d.editing.Target ||
		strings.TrimSpace(d.name) != d.editing.Name ||
		strings.TrimSpace(d.icon) != d.editing.Icon ||
		d.iconImage != d.editing.IconImage ||
		d.avatar != d.editing.Avatar ||
		strings.TrimSpace(d.user) != d.editing.User ||
		strings.TrimSpace(d.port) != portStr ||
		strings.TrimSpace(d.home) != d.editing.Home ||
		strings.TrimSpace(d.exe) != d.editing.Executable
}

func (a *app) detailTargetView(owner *app, hostID string) (target *app, isActive bool, connected bool) {
	if owner.views == nil || hostID == "" {
		return nil, false, false
	}
	target = owner.views.all[hostID]
	if target == nil {
		return nil, false, false
	}
	isActive = owner.views.active.Load() == target
	if target.host != nil {
		connected = target.host.snapshot().Connected && !target.connecting
	}
	return target, isActive, connected
}

func detailLiveKey(hostID string, target *app) string {
	if target == nil || target.host == nil {
		return ""
	}
	s := target.host.snapshot()
	if !s.Connected || target.connecting {
		return ""
	}
	return fmt.Sprintf("%s|%s|%d|%d", hostID, s.Desktop.InstanceID, s.Generation, target.viewGeneration.Load())
}

// refreshHostDetails 仅对当前显示且已连接的远端主机拉取实时 daemon.info 与终端内存明细。
func (a *app) refreshHostDetails(owner *app, d *hostDialogState) {
	owner.cancelHostDetails()
	target, isActive, connected := a.detailTargetView(owner, d.editing.ID)
	if !isActive || !connected || target == nil {
		d.detail.liveKey = ""
		d.detail.loadingInfo = false
		d.detail.loadingMem = false
		return
	}
	r := target.request()
	if r.client == nil {
		return
	}
	gen := d.gen
	liveKey := detailLiveKey(d.editing.ID, target)
	ctx, cancel := context.WithCancel(owner.windowContext())
	d.detail.ctx = ctx
	d.detail.cancel = cancel
	d.detail.liveKey = liveKey
	d.detail.fetchedGen = gen
	d.detail.loadingInfo = true
	d.detail.loadingMem = true
	d.detail.infoErr = ""
	d.detail.memErr = ""
	d.detail.memSeq++
	memSeq := d.detail.memSeq
	memCtx, memCancel := context.WithCancel(ctx)
	d.detail.memCancel = memCancel

	var expanded []string
	for id, open := range d.detail.memExpanded {
		if open {
			expanded = append(expanded, id)
		}
	}

	go func() {
		qctx, qcancel := context.WithTimeout(ctx, 6*time.Second)
		defer qcancel()
		info, err := r.client.RemoteInfo(qctx)
		owner.update(func() {
			if !owner.hostDlg.open || owner.hostDlg.gen != gen || owner.hostDlg.detail.liveKey != liveKey || ctx.Err() != nil || !r.current() {
				return
			}
			owner.hostDlg.detail.loadingInfo = false
			if err != nil {
				owner.hostDlg.detail.infoErr = errtext.Text(err)
				return
			}
			cp := info
			owner.hostDlg.detail.info = &cp
			target.remoteInfo = &cp
			if target.host != nil {
				target.remoteInfoGen = target.host.snapshot().Generation
			}
			if info.Platform != "" {
				target.platform = info.Platform
			}
		})
	}()

	go func() {
		qctx, qcancel := context.WithTimeout(memCtx, 5*time.Second)
		defer qcancel()
		mem, err := r.client.DaemonMemory(qctx, expanded)
		owner.update(func() {
			if !owner.hostDlg.open || owner.hostDlg.gen != gen || owner.hostDlg.detail.liveKey != liveKey || owner.hostDlg.detail.memSeq != memSeq || memCtx.Err() != nil || !r.current() {
				return
			}
			owner.hostDlg.detail.loadingMem = false
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					owner.hostDlg.detail.memUnsupported = true
					owner.hostDlg.detail.mem = nil
					return
				}
				owner.hostDlg.detail.memErr = errtext.Text(err)
				return
			}
			cp := mem
			owner.hostDlg.detail.memUnsupported = false
			owner.hostDlg.detail.mem = &cp
		})
	}()
}

func (a *app) reloadHostDetailMemory(owner *app, d *hostDialogState) {
	target, isActive, connected := a.detailTargetView(owner, d.editing.ID)
	if !isActive || !connected || target == nil {
		return
	}
	r := target.request()
	if r.client == nil {
		return
	}
	if d.detail.memCancel != nil {
		d.detail.memCancel()
		d.detail.memCancel = nil
	}
	parent := d.detail.ctx
	if parent == nil {
		parent = owner.windowContext()
	}
	memCtx, memCancel := context.WithCancel(parent)
	d.detail.memCancel = memCancel
	d.detail.memSeq++
	seq := d.detail.memSeq
	gen := d.gen
	liveKey := d.detail.liveKey
	d.detail.loadingMem = true
	d.detail.memErr = ""
	var expanded []string
	for id, open := range d.detail.memExpanded {
		if open {
			expanded = append(expanded, id)
		}
	}
	go func() {
		qctx, qcancel := context.WithTimeout(memCtx, 5*time.Second)
		defer qcancel()
		mem, err := r.client.DaemonMemory(qctx, expanded)
		owner.update(func() {
			if !owner.hostDlg.open || owner.hostDlg.gen != gen || owner.hostDlg.detail.liveKey != liveKey || owner.hostDlg.detail.memSeq != seq || memCtx.Err() != nil || !r.current() {
				return
			}
			owner.hostDlg.detail.loadingMem = false
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					owner.hostDlg.detail.memUnsupported = true
					owner.hostDlg.detail.mem = nil
					return
				}
				owner.hostDlg.detail.memErr = errtext.Text(err)
				return
			}
			cp := mem
			owner.hostDlg.detail.memUnsupported = false
			owner.hostDlg.detail.mem = &cp
		})
	}()
}

func (a *app) hostOverviewTab(owner *app, d *hostDialogState) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	h := d.editing
	target, isActive, connected := a.detailTargetView(owner, h.ID)
	connState := owner.remoteHostConnState(h.ID)

	// 概览打开期间若完成连接、切换到当前主机或更换实例/连接代次，自动拉取最新详情；热升级进行中暂停拉取；离开或断开时立即取消在途请求。
	if isActive && connected && target != nil {
		if !target.upgrading.Load() {
			if key := detailLiveKey(h.ID, target); key != "" && key != d.detail.liveKey {
				a.refreshHostDetails(owner, d)
			}
		}
	} else if d.detail.liveKey != "" {
		owner.cancelHostDetails()
		d.detail.liveKey = ""
		d.detail.loadingInfo = false
		d.detail.loadingMem = false
	}

	// 顶部状态头：主机图标 + 名称/目标 + 连接状态点与单一步骤主动作（Modal 内遵循单闭合边框，使用底色填充不画框）。
	mono := "SH"
	if cands := monogramCandidates(h.Name); len(cands) > 0 {
		mono = cands[0]
	}
	// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("host-overview-head").Style(style.Padding(12), style.Gap(12), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
		// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(style.Width(navigationBox()), style.Height(navigationBox()), style.NoShrink(true), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center), style.Background(p.tint)).Children(func() {
			a.hostTileGlyph(h, mono, style.Palette.Accent)
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(h.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Ellipsis("…"))
			ui.Text(h.Target).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
				dotColor, statusLabel := a.hostDetailStatusDisplay(m, target, isActive, connState)
				// TODO(mygo 1.0): .Background(dotColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Width(hostStatusDotInner()), style.Height(hostStatusDotInner()), style.Radius(full(hostStatusDotInner())), style.Background(dotColor), style.NoShrink(true))
				ui.Text(statusLabel).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
			})
		})
		a.hostOverviewPrimaryAction(owner, d, target, isActive, connected, connState)
	})

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !isActive {
		ui.Text(m.HostOverviewInactiveNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
	} else if !connected && (target == nil || !target.connecting) {
		ui.Text(m.HostOverviewDisconnectedNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
	}

	// 合并实时 info 与内存快照（非活动/断开时展示最近一次已知信息）。
	info := d.detail.info
	if info == nil && target != nil {
		info = target.remoteInfo
	}

	// 一、服务端身份与版本
	hline()
	a.hostOverviewServerSection(owner, d, target, isActive, connected, info)

	// 二、服务端检查更新与热升级、资源占用（仅活动且已连接时展示实时面板）
	if isActive && connected && target != nil {
		hline()
		a.hostOverviewUpgradeSection(owner, d, target, info)
		hline()
		a.hostOverviewResourcesSection(owner, d, target)
	}
}

func (a *app) hostDetailStatusDisplay(m locales.Messages, target *app, isActive bool, st hostConnState) (style.Color, string) {
	c := ui.Current()
	t, p := c.Theme(), colors(c.Theme())
	switch st {
	case hostConnOnline:
		if isActive {
			return p.sage, m.HostStatusControlled()
		}
		return p.sage, m.HostStatusPooled()
	case hostConnConnecting:
		if target != nil {
			return p.honey, target.connectStageText(m)
		}
		return p.honey, m.HostConnecting()
	case hostConnUpgrading:
		if target != nil {
			return p.honey, target.upgradeStageText(m)
		}
		return p.honey, m.HostUpgrading()
	case hostConnViewing:
		if target != nil && target.host != nil {
			s := target.host.snapshot()
			if s.Desktop.Owner != "" && s.Desktop.Owner != target.host.controllerID {
				return p.honey, m.HostViewingOwner(s.Desktop.Label)
			}
		}
		return p.honey, m.HostViewing()
	case hostConnError:
		return style.Palette.Danger, m.HostStatusError()
	default:
		return p.faint, m.HostDisconnected()
	}
}

func (a *app) hostOverviewPrimaryAction(owner *app, d *hostDialogState, target *app, isActive, connected bool, st hostConnState) {
	m := L()
	h := d.editing
	switch {
	case !isActive:
		// TODO(mygo 1.0): this handler changes d.detail.info, d.detail.mem, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		pressable(textButton(m.HostSwitchHere())).OnClick(func() {
			a.openHost(h)
			d.detail.info, d.detail.mem = nil, nil
			a.refreshHostDetails(owner, d)
		})
	case st == hostConnUpgrading:
		if target != nil && target.upgradeCancel != nil {
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.HostUpgradeCancelBtn())).OnClick(func() {
				if owner.hosts != nil {
					owner.hosts.cancelHostUpgrade(h.ID)
				}
			})
		}
	case st == hostConnConnecting:
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		pressable(textButton(m.HostCancelConnect())).OnClick(func() {
			if owner.hosts != nil {
				owner.hosts.disconnect(h.ID)
			}
		})
	case !connected:
		// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
		pressable(accentButton(m.HostConnect())).OnClick(func() {
			a.selectRemoteHost(h)
		})
	case target != nil && target.host != nil && !target.host.snapshot().Controlled:
		snap := target.host.snapshot()
		// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
		pressable(accentButton(m.HostTake())).OnClick(func() {
			target.takeHost(m, snap)
		})
	default:
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		pressable(textButton(m.HostDisconnect())).OnClick(func() {
			if owner.hosts != nil {
				owner.hosts.disconnect(h.ID)
			}
		})
	}
}

func (a *app) hostOverviewServerSection(owner *app, d *hostDialogState, target *app, isActive, connected bool, info *rpc.RemoteInfo) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Row().Style(style.Align(style.Center)).Children(func() {
		ui.Text(m.HostOverviewSectionServer()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Grow(1))
		if isActive && connected && (target == nil || !target.upgrading.Load()) {
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			pressable(iconButtonSized(iconRefresh, m.CommonRefresh(), compactBox(), smallIcon())).OnClick(func() {
				a.refreshHostDetails(owner, d)
			})
		}
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if d.detail.loadingInfo && info == nil && (target == nil || target.daemon.Version == "") {
		ui.Text(m.HostDetailLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		return
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if d.detail.infoErr != "" {
		ui.Text(d.detail.infoErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
	}

	version, build, edition := "", "", ""
	platform, arch, home := "", "", ""
	pid := 0
	var startedAt time.Time
	if target != nil {
		version, build, edition = target.daemon.Version, target.daemon.Build, target.daemon.Edition
		home, pid, startedAt = target.daemon.Home, target.daemon.Pid, target.daemon.StartedAt
		platform = target.targetPlatform()
	}
	managed := false
	if info != nil {
		if info.Version != "" {
			version = info.Version
		}
		if info.Build != "" {
			build = info.Build
		}
		if info.Edition != "" {
			edition = info.Edition
		}
		if info.Platform != "" {
			platform = info.Platform
		}
		if info.Arch != "" {
			arch = info.Arch
		}
		if info.Home != "" {
			home = info.Home
		}
		managed = info.Managed
	}

	ui.Column().Style(style.Gap(6)).Children(func() {
		if edition != "" {
			edLabel := m.HostEditionFull()
			if edition == "headless" {
				if managed {
					edLabel = m.HostEditionHeadlessManaged()
				} else {
					edLabel = m.HostEditionHeadlessCustom()
				}
			}
			hostDetailKV(m.HostFieldEdition(), edLabel, false)
		}
		if version != "" {
			verText := version
			if commit, _, _ := strings.Cut(strings.TrimSpace(build), " "); commit != "" && commit != "dev" && !strings.Contains(commit, "T") {
				if len(commit) > 7 {
					commit = commit[:7]
				}
				verText = version + " (" + commit + ")"
			}
			hostDetailKV(m.HostFieldVersion(), verText, true)
		}
		if platform != "" {
			sys := hostPlatformLabel(platform, arch)
			hostDetailKV(m.HostFieldPlatform(), sys, false)
		}
		if isActive && connected && pid > 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(m.HostFieldProcess()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Width(sz(88)), style.NoShrink(true))
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Text(m.HostProcessPid(strconv.Itoa(pid))).Style(style.FontSize(fsSmall), style.Font(monoFont), style.FontFeatures("tnum"), style.TextColor(style.Palette.Text), style.SingleLine(true))
					if !startedAt.IsZero() {
						ui.Text(m.HostProcessUp(formatHostUptime(m, time.Since(startedAt)))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					}
				})
			})
		}
		if home != "" {
			a.hostDetailCopyRow(d, "home", m.HostFieldDataDir(), home)
		}
	})
}

func (a *app) hostOverviewUpgradeSection(owner *app, d *hostDialogState, target *app, info *rpc.RemoteInfo) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	ui.Text(m.HostOverviewSectionUpgrade()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if info == nil && d.detail.loadingInfo {
		ui.Text(m.HostDetailLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		return
	}
	edition := target.daemon.Edition
	managed := false
	if info != nil {
		if info.Edition != "" {
			edition = info.Edition
		}
		managed = info.Managed
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if edition != "" && edition != "headless" {
		ui.Text(m.HostUpgradeFullAppNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
		return
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !managed || d.editing.Executable != "" {
		ui.Text(m.HostUpgradeUnmanagedNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
		return
	}

	controlled := target.host != nil && target.host.snapshot().Controlled

	ui.Column().Style(style.Gap(8)).Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if target.upgrading.Load() {
			// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Padding(8, 12), style.Gap(8), style.Radius(rRow), style.Background(p.fill)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					if c.Preferences().ReduceMotion {
						// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Icon(iconHexOutline).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.NoShrink(true))
					} else {
						hexSpinner(fsSmall, p.honey, target.upgradeStageText(m))
					}
					ui.Text(target.upgradeStageText(m)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
					if target.upgradeCancel != nil {
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						pressable(textButton(m.HostUpgradeCancelBtn())).OnClick(func() {
							if owner.hosts != nil {
								owner.hosts.cancelHostUpgrade(d.editing.ID)
							}
						})
					}
				})
				if target.upgradeStage == remote.StageUpload {
					const barH = 4
					pct := int(math.Round(target.upgradePct * 100))
					if pct < 0 {
						pct = 0
					}
					if pct > 100 {
						pct = 100
					}
					// TODO(mygo 1.0): .Background(p.wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Height(barH), style.Radius(full(barH)), style.Background(p.wash), style.NoShrink(true)).Children(func() {
						if pct > 0 {
							// TODO(mygo 1.0): .WidthPercent(float32(max(pct, 3))) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(style.Height(barH), style.Radius(full(barH)), style.Width(style.Percent(float32(max(pct, 3)))), style.Background(style.Palette.Accent))
						}
					})
				}
			})
			return
		}

		// 检查结果或默认说明（缓存仅在当前实例/版本/构建/tag 仍一致时有效，避免陈旧结果误导）
		var chk *remote.ServerUpgradeCheck
		if target.upgradeCheck != nil && (info == nil || target.upgradeCheckKey == "" || target.upgradeCheckKey == upgradeCheckIdentity(*info)) {
			chk = target.upgradeCheck
		}
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case target.upgradeChecking:
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				if !c.Preferences().ReduceMotion {
					hexSpinner(fsSmall, style.Palette.TextMuted, m.HostUpgradeChecking())
				}
				ui.Text(m.HostUpgradeChecking()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			})
		case chk != nil:
			ver := formatUpgradeVersion(chk.TargetVersion, chk.TargetCommit)
			switch {
			case chk.Available:
				msg := m.HostUpgradeAvailableRemote(ver)
				if chk.Source == "local" {
					msg = m.HostUpgradeAvailableLocal(ver)
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					// TODO(mygo 1.0): .Background(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Width(hostStatusDotInner()), style.Height(hostStatusDotInner()), style.Radius(full(hostStatusDotInner())), style.Background(p.sage), style.NoShrink(true))
					ui.Text(msg).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1))
				})
			case chk.DesktopTooOld:
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.HostUpgradeDesktopTooOld(ver, chk.DesktopVersion)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(p.honey), style.LineHeight(1.5))
			default:
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					// TODO(mygo 1.0): .Background(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Width(hostStatusDotInner()), style.Height(hostStatusDotInner()), style.Radius(full(hostStatusDotInner())), style.Background(p.sage), style.NoShrink(true))
					ui.Text(m.HostUpgradeUpToDate()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				})
			}
		default:
			ui.Text(m.HostUpgradeHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if target.upgradeNotice != "" {
			// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(target.upgradeNotice).Style(style.FontSize(fsSmall), style.TextColor(p.sage), style.LineHeight(1.5))
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if target.upgradeCheckErr != "" {
			ui.Text(target.upgradeCheckErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if target.upgradeErr != "" {
			ui.Text(target.upgradeErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		}

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if !controlled {
			ui.Text(m.HostUpgradeViewOnlyNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			return
		}

		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			checkDisabled := target.upgradeChecking || info == nil
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if pressable(textButton(m.HostUpgradeCheckBtn()).Disabled(checkDisabled)).Clicked() && !checkDisabled {
				if owner.hosts != nil {
					owner.hosts.checkHostUpgrade(d.editing.ID, *info)
				}
			}
			if chk != nil && chk.Available {
				runDisabled := target.upgradeChecking
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(accentButton(m.HostUpgradeRunBtn()).Disabled(runDisabled)).Clicked() && !runDisabled {
					if owner.hosts != nil {
						owner.hosts.upgradeRemote(d.editing.ID)
					}
				}
			}
		})
	})
}

func formatUpgradeVersion(version, commit string) string {
	c := strings.TrimSpace(commit)
	if c != "" && c != "dev" {
		if len(c) > 7 {
			c = c[:7]
		}
		return version + " (" + c + ")"
	}
	return version
}

func (a *app) hostOverviewResourcesSection(owner *app, d *hostDialogState, target *app) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	ui.Text(m.HostOverviewSectionResources()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
	ui.Column().Style(style.Gap(6)).Children(func() {
		hostDetailKV(m.HostResDaemonMem(), mb(target.daemon.FootprintKB), true)
		total := max(target.daemon.Terminals, target.daemon.Running)
		hostDetailKV(m.HostResTerminals(), m.HostResTerminalsCount(target.daemon.Running, total), true)
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case d.detail.memUnsupported:
			ui.Text(m.HostResLegacyNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
		case d.detail.loadingMem && d.detail.mem == nil:
			hostDetailKV(m.HostResTermsMem(), m.HostDetailLoading(), false)
		case d.detail.memErr != "":
			ui.Text(d.detail.memErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		case d.detail.mem != nil:
			hostDetailKV(m.HostResTermsMem(), mb(d.detail.mem.TotalKB), true)
			if len(d.detail.mem.Workspaces) > 0 {
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(style.Padding(6, 8), style.Gap(4), style.Radius(rRow), style.Background(p.fill)).Children(func() {
					for _, ws := range d.detail.mem.Workspaces {
						ui.Column().Key("dm-ws-" + ws.ID).Style(style.Gap(2)).Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								ui.Icon(iconFolder).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.NoShrink(true))
								ui.Text(target.workspaceRecordLabel(m, ws.ID, ws.Label)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
								ui.Text(mb(ws.KB)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.TextColor(style.Palette.Text), style.NoShrink(true))
							})
							for _, term := range ws.Terminals {
								open := d.detail.memExpanded[term.ID]
								row := ui.Row().Key("dm-t-"+term.ID).Style(style.Height(sz(24)), style.Padding(0, 6), style.Gap(6), style.Radius(rSmall), style.Align(style.Center)).Role(ui.RoleButton).Label(term.Title)
								// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
								if row.Hovered() {
									// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
									row.Background(p.wash)
								}
								row.Children(func() {
									chev := iconChevron
									if open {
										chev = iconDown
									}
									ui.Icon(chev).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
									if term.Agent != "" {
										agentTile(term.Agent, smallIcon())
									} else {
										ui.Icon(iconTerminal).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
									}
									label := term.Title
									if label == "" {
										label = m.TermName()
									}
									ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
									ui.Text(mb(term.KB)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
								})
								// TODO(mygo 1.0): this handler changes d.detail.memExpanded, d.detail.memExpanded[term.ID], which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
								row.OnClick(func() {
									if d.detail.memExpanded == nil {
										d.detail.memExpanded = map[string]bool{}
									}
									d.detail.memExpanded[term.ID] = !open
									if !open && len(term.Procs) == 0 {
										a.reloadHostDetailMemory(owner, d)
									}
								})
								if open {
									if len(term.Procs) == 0 && d.detail.loadingMem {
										ui.Text(m.HostDetailLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(0, 0, 0, 24))
									}
									for i, pr := range term.Procs {
										name := pr.Name
										if pr.Count > 1 {
											name = fmt.Sprintf("%s ×%d", pr.Name, pr.Count)
										}
										row := ui.Row().Key(fmt.Sprintf("dm-p-%s-%d", term.ID, i)).Style(style.Padding(0, 6, 0, 24), style.Gap(8), style.Align(style.Center)).Children(func() {
											ui.Text(name).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
											ui.Text(mb(pr.KB)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
										})
										if pr.Path != "" {
											row.Tooltip(pr.Path)
										}
									}
								}
							}
						})
					}
				})
			}
			if d.detail.mem.Truncated {
				ui.Text(m.HostResTruncated()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			}
		}
	})
}

func hostDetailKV(label, value string, mono bool) {
	ui.Row().Style(style.Gap(8), style.Align(style.Start)).Children(func() {
		ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Width(sz(88)), style.NoShrink(true))
		v := ui.Text(value).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1))
		if mono {
			// TODO(mygo 1.0): .FontFeatures() is gone: s.Columns(…) or s.Rows(…) in the element's Style make it a grid
			// TODO(mygo 1.0): .Font is an attribute now: put s.Font(…) in the element's Style, given a signal or a function of the state
			v.Font(monoFont).FontFeatures("tnum")
		}
	})
}

func (a *app) hostDetailCopyRow(d *hostDialogState, key, label, value string) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Width(sz(88)), style.NoShrink(true))
		ui.Text(value).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1))
		tip := m.CommonCopyPath()
		if d.detail.copiedKey == key && time.Since(d.detail.copiedAt) < 2*time.Second {
			tip = m.HostDetailCopied()
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(2*time.Second - time.Since(d.detail.copiedAt))
		}
		// TODO(mygo 1.0): this handler changes d.detail.copiedKey, d.detail.copiedAt, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
		pressable(iconButtonSized(iconCopy, tip, compactBox(), smallIcon())).OnClick(func() {
			c.WriteClipboard(value)
			d.detail.copiedKey, d.detail.copiedAt = key, time.Now()
		})
	})
}

func hostPlatformLabel(goos, arch string) string {
	osName := goos
	switch goos {
	case "darwin":
		osName = "macOS"
	case "linux":
		osName = "Linux"
	}
	if arch != "" {
		return osName + " (" + arch + ")"
	}
	return osName
}

func formatHostUptime(m locales.Messages, d time.Duration) string {
	if d < time.Minute {
		return m.HostUptimeSeconds()
	}
	totalMins := int(d / time.Minute)
	days := totalMins / (24 * 60)
	hours := (totalMins % (24 * 60)) / 60
	mins := totalMins % 60
	if days > 0 {
		return m.HostUptimeDays(days, hours)
	}
	if hours > 0 {
		return m.HostUptimeHours(hours, mins)
	}
	return m.HostUptimeMins(mins)
}
