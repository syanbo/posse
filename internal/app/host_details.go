package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	copyCancel     func()
	wolSending     bool
	wolNotice      string
	wolErr         string
}

func (a *app) cancelHostDetails() {
	owner := a.windowOwner()
	if owner.hostDlg.detail.copyCancel != nil {
		owner.hostDlg.detail.copyCancel()
		owner.hostDlg.detail.copyCancel = nil
	}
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
	return d.transport != d.editing.EffectiveTransport() ||
		strings.TrimSpace(d.target) != d.editing.Target ||
		strings.TrimSpace(d.directAddr) != d.editing.DirectAddr ||
		strings.TrimSpace(d.tailscaleIP) != d.editing.TailscaleIP ||
		!strings.EqualFold(strings.TrimSpace(d.peerFP), d.editing.PeerFingerprint) ||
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
	d.detail.infoErr = ""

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

	a.fetchHostDetailMemory(owner, d, r)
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
	a.fetchHostDetailMemory(owner, d, r)
}

func (a *app) fetchHostDetailMemory(owner *app, d *hostDialogState, r appRequest) {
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

func hostStatusDotBox(col style.Color) {
	ui.Box().Style(style.Width(hostStatusDotInner()), style.Height(hostStatusDotInner()), style.Radius(full(hostStatusDotInner())), style.Background(col), style.NoShrink(true))
}

func hostMutedNote(text string) {
	mutedText(text, style.LineHeight(1.5))
}

func hostSectionTitle(title string, extra ...style.Attr) {
	attrs := append([]style.Attr{style.FontWeight(style.Weight(fwMedium))}, extra...)
	mutedText(title, attrs...)
}

func (a *app) hostOverviewTab(owner *app, d *hostDialogState) {
	_, p := curPalette()
	m := L()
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
	ui.Row().Key("host-overview-head").Style(style.Padding(12), style.Gap(12), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(navigationBox()), style.Height(navigationBox()), style.NoShrink(true), style.Radius(rControl), style.Align(style.Center), style.Justify(style.Center), style.Background(p.tint)).Children(func() {
			a.hostTileGlyph(h, mono, style.Palette.Accent)
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			bodyText(h.Name, style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Ellipsis("…"))
			mutedText(cmp.Or(h.Target, h.DirectAddr, h.TailscaleIP), style.Font(monoFont), style.SingleLine(true), style.Ellipsis("…"))
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
				dotColor, statusLabel := a.hostDetailStatusDisplay(m, target, isActive, connState)
				hostStatusDotBox(dotColor)
				mutedText(statusLabel, style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
			})
		})
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			if !connected && h.WoLMAC != "" {
				wakeLbl := m.HostWoLWakeBtn()
				if d.detail.wolSending {
					wakeLbl = m.HostWoLWaking()
				}
				pressable(textButton(wakeLbl).Disabled(d.detail.wolSending)).OnClick(func() {
					a.triggerHostWoL(owner, d, h)
				})
			}
			a.hostOverviewPrimaryAction(owner, d, target, isActive, connected, connState)
		})
	})

	if d.detail.wolNotice != "" {
		smallText(d.detail.wolNotice, p.sage)
	} else if d.detail.wolErr != "" {
		smallText(d.detail.wolErr, style.Palette.Danger)
	}

	if !isActive {
		hostMutedNote(m.HostOverviewInactiveNote())
	} else if !connected && (target == nil || !target.connecting) {
		hostMutedNote(m.HostOverviewDisconnectedNote())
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
	_, p := curPalette()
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

func (a *app) triggerHostWoL(owner *app, d *hostDialogState, h remote.Host) {
	if d.detail.wolSending || h.WoLMAC == "" {
		return
	}
	m := L()
	gen := d.gen
	d.detail.wolSending = true
	d.detail.wolNotice = ""
	d.detail.wolErr = ""
	// 挑选可用的跨网段在线中继主机：优先显式配置的 WoLRelayHost，其次同子网在线主机，最后任意在线主机。
	var relay remote.WoLCaller
	if owner != nil && owner.views != nil {
		pickClient := func(id string) remote.WoLCaller {
			if id == "" || id == h.ID || id == localHostID {
				return nil
			}
			v := owner.views.all[id]
			if v == nil || v.host == nil {
				return nil
			}
			snap := v.host.snapshot()
			if snap.Connected && snap.Client != nil {
				return snap.Client
			}
			return nil
		}
		if h.WoLRelayHost != "" {
			relay = pickClient(h.WoLRelayHost)
		}
		if relay == nil && h.WoLSubnet != "" {
			for _, cand := range owner.hostMenu.hosts {
				if cand.ID != h.ID && cand.WoLSubnet == h.WoLSubnet {
					if c := pickClient(cand.ID); c != nil {
						relay = c
						break
					}
				}
			}
		}
		if relay == nil {
			for _, cand := range owner.hostMenu.hosts {
				if c := pickClient(cand.ID); c != nil {
					relay = c
					break
				}
			}
		}
	}
	a.markDirty()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := remote.WakeHost(ctx, h, relay)
		owner.update(func() {
			if !owner.hostDlg.open || owner.hostDlg.gen != gen {
				return
			}
			owner.hostDlg.detail.wolSending = false
			if err != nil {
				owner.hostDlg.detail.wolErr = errtext.Text(err)
			} else if res.Via == "relay" {
				owner.hostDlg.detail.wolNotice = m.HostWoLSentRelay(cmp.Or(res.Subnet, h.WoLSubnet))
			} else {
				owner.hostDlg.detail.wolNotice = m.HostWoLSentDirect(cmp.Or(res.Subnet, h.WoLSubnet))
			}
			owner.markDirty()
		})
	}()
}

func (a *app) hostOverviewPrimaryAction(owner *app, d *hostDialogState, target *app, isActive, connected bool, st hostConnState) {
	m := L()
	h := d.editing
	switch {
	case !isActive:
		pressable(textButton(m.HostSwitchHere())).OnClick(func() {
			a.openHost(h)
			d.detail.info, d.detail.mem = nil, nil
			a.refreshHostDetails(owner, d)
			a.markDirty()
		})
	case st == hostConnUpgrading:
		if target != nil && target.upgradeCancel != nil {
			pressable(textButton(m.HostUpgradeCancelBtn())).OnClick(func() {
				if owner.hosts != nil {
					owner.hosts.cancelHostUpgrade(h.ID)
				}
				a.markDirty()
			})
		}
	case st == hostConnConnecting:
		pressable(textButton(m.HostCancelConnect())).OnClick(func() {
			if owner.hosts != nil {
				owner.hosts.disconnect(h.ID)
			}
			a.markDirty()
		})
	case !connected:
		pressable(accentButton(m.HostConnect())).OnClick(func() {
			a.selectRemoteHost(h)
			a.markDirty()
		})
	case target != nil && target.host != nil && !target.host.snapshot().Controlled:
		snap := target.host.snapshot()
		pressable(accentButton(m.HostTake())).OnClick(func() {
			target.takeHost(m, snap)
			a.markDirty()
		})
	default:
		pressable(textButton(m.HostDisconnect())).OnClick(func() {
			if owner.hosts != nil {
				owner.hosts.disconnect(h.ID)
			}
			a.markDirty()
		})
	}
}

func (a *app) hostOverviewServerSection(owner *app, d *hostDialogState, target *app, isActive, connected bool, info *rpc.RemoteInfo) {
	m := L()
	ui.Row().Style(style.Align(style.Center)).Children(func() {
		hostSectionTitle(m.HostOverviewSectionServer(), style.Grow(1))
		if isActive && connected && (target == nil || !target.upgrading.Load()) {
			pressable(iconButtonSized(iconRefresh, m.CommonRefresh(), compactBox(), smallIcon())).OnClick(func() {
				a.refreshHostDetails(owner, d)
				a.markDirty()
			})
		}
	})
	if d.detail.loadingInfo && info == nil && (target == nil || target.daemon.Version == "") {
		mutedText(m.HostDetailLoading())
		return
	}
	if d.detail.infoErr != "" {
		smallText(d.detail.infoErr, style.Palette.Danger)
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
				verText = formatUpgradeVersion(version, commit)
			}
			hostDetailKV(m.HostFieldVersion(), verText, true)
		}
		if platform != "" {
			hostDetailKV(m.HostFieldPlatform(), hostPlatformLabel(platform, arch), false)
		}
		if isActive && connected && pid > 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				mutedText(m.HostFieldProcess(), style.Width(sz(88)), style.NoShrink(true))
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
					smallText(m.HostProcessPid(strconv.Itoa(pid)), style.Palette.Text, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true))
					if !startedAt.IsZero() {
						mutedText(m.HostProcessUp(formatHostUptime(m, time.Since(startedAt))), style.FontFeatures("tnum"), style.SingleLine(true))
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
	_, p := curPalette()
	m := L()
	hostSectionTitle(m.HostOverviewSectionUpgrade())
	if info == nil && d.detail.loadingInfo {
		mutedText(m.HostDetailLoading())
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
	if d.editing.EffectiveTransport() != remote.TransportSSH {
		hostMutedNote(m.HostUpgradeDirectNote())
		return
	}
	if edition != "" && edition != "headless" {
		hostMutedNote(m.HostUpgradeFullAppNote())
		return
	}
	if !managed || d.editing.Executable != "" {
		hostMutedNote(m.HostUpgradeUnmanagedNote())
		return
	}

	controlled := target.host != nil && target.host.snapshot().Controlled

	ui.Column().Style(style.Gap(8)).Children(func() {
		if target.upgrading.Load() {
			ui.Column().Style(style.Padding(8, 12), style.Gap(8), style.Radius(rRow), style.Background(p.fill)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					stage := target.upgradeStageText(m)
					hostSpinnerIcon(c, p.honey, stage)
					smallText(stage, style.Palette.Text, style.FontFeatures("tnum"), style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
					if target.upgradeCancel != nil {
						pressable(textButton(m.HostUpgradeCancelBtn())).OnClick(func() {
							if owner.hosts != nil {
								owner.hosts.cancelHostUpgrade(d.editing.ID)
							}
							a.markDirty()
						})
					}
				})
				if target.upgradeStage == remote.StageUpload {
					const barH = 4
					pct := clampPercent(target.upgradePct)
					ui.Box().Style(style.Height(barH), style.Radius(full(barH)), style.Background(p.wash), style.NoShrink(true)).Children(func() {
						if pct > 0 {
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
		switch {
		case target.upgradeChecking:
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				if !reduceMotion(c) {
					hexSpinner(fsSmall, style.Palette.TextMuted, m.HostUpgradeChecking())
				}
				mutedText(m.HostUpgradeChecking())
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
					hostStatusDotBox(p.sage)
					smallText(msg, style.Palette.Text, style.FontFeatures("tnum"), style.Grow(1), style.Shrink(1))
				})
			case chk.DesktopTooOld:
				smallText(m.HostUpgradeDesktopTooOld(ver, chk.DesktopVersion), p.honey, style.FontFeatures("tnum"), style.LineHeight(1.5))
			default:
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					hostStatusDotBox(p.sage)
					mutedText(m.HostUpgradeUpToDate())
				})
			}
		default:
			hostMutedNote(m.HostUpgradeHint())
		}

		if target.upgradeNotice != "" {
			smallText(target.upgradeNotice, p.sage, style.LineHeight(1.5))
		}
		if target.upgradeCheckErr != "" {
			smallText(target.upgradeCheckErr, style.Palette.Danger)
		}
		if target.upgradeErr != "" {
			smallText(target.upgradeErr, style.Palette.Danger)
		}

		if !controlled {
			hostMutedNote(m.HostUpgradeViewOnlyNote())
			return
		}

		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			checkDisabled := target.upgradeChecking || info == nil
			pressable(textButton(m.HostUpgradeCheckBtn()).Disabled(checkDisabled)).OnClick(func() {
				if !checkDisabled && owner.hosts != nil {
					owner.hosts.checkHostUpgrade(d.editing.ID, *info)
					a.markDirty()
				}
			})
			if chk != nil && chk.Available {
				runDisabled := target.upgradeChecking
				pressable(accentButton(m.HostUpgradeRunBtn()).Disabled(runDisabled)).OnClick(func() {
					if !runDisabled && owner.hosts != nil {
						owner.hosts.upgradeRemote(d.editing.ID)
						a.markDirty()
					}
				})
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
	_, p := curPalette()
	m := L()
	hostSectionTitle(m.HostOverviewSectionResources())
	ui.Column().Style(style.Gap(6)).Children(func() {
		hostDetailKV(m.HostResDaemonMem(), mb(target.daemon.FootprintKB), true)
		total := max(target.daemon.Terminals, target.daemon.Running)
		hostDetailKV(m.HostResTerminals(), m.HostResTerminalsCount(target.daemon.Running, total), true)
		switch {
		case d.detail.memUnsupported:
			hostMutedNote(m.HostResLegacyNote())
		case d.detail.loadingMem && d.detail.mem == nil:
			hostDetailKV(m.HostResTermsMem(), m.HostDetailLoading(), false)
		case d.detail.memErr != "":
			smallText(d.detail.memErr, style.Palette.Danger)
		case d.detail.mem != nil:
			hostDetailKV(m.HostResTermsMem(), mb(d.detail.mem.TotalKB), true)
			if len(d.detail.mem.Workspaces) > 0 {
				ui.Column().Style(style.Padding(6, 8), style.Gap(4), style.Radius(rRow), style.Background(p.fill)).Children(func() {
					for _, ws := range d.detail.mem.Workspaces {
						ui.Column().Key("dm-ws-" + ws.ID).Style(style.Gap(2)).Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								styledIcon(iconFolder, fsSmall, style.Palette.Accent)
								smallText(target.workspaceRecordLabel(m, ws.ID, ws.Label), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
								smallText(mb(ws.KB), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.NoShrink(true))
							})
							for _, term := range ws.Terminals {
								term := term
								open := d.detail.memExpanded[term.ID]
								row := ui.Row().Key("dm-t-"+term.ID).Style(
									style.Height(sz(24)),
									style.Padding(0, 6),
									style.Gap(6),
									style.Radius(rSmall),
									style.Align(style.Center),
									style.Background(style.Transparent),
									style.Hover(style.Background(p.wash)),
									hoverColorTransition,
								).Role(ui.RoleButton).Label(term.Title)
								row.Children(func() {
									chev := iconChevron
									if open {
										chev = iconDown
									}
									styledIcon(chev, fsSmall, style.Palette.TextMuted)
									if term.Agent != "" {
										agentTile(term.Agent, smallIcon())
									} else {
										styledIcon(iconTerminal, fsSmall, style.Palette.TextMuted)
									}
									label := term.Title
									if label == "" {
										label = m.TermName()
									}
									mutedText(label, style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
									mutedText(mb(term.KB), style.FontFeatures("tnum"), style.NoShrink(true))
								})
								row.OnClick(func() {
									if d.detail.memExpanded == nil {
										d.detail.memExpanded = map[string]bool{}
									}
									d.detail.memExpanded[term.ID] = !open
									if !open && len(term.Procs) == 0 {
										a.reloadHostDetailMemory(owner, d)
									}
									a.markDirty()
								})
								if open {
									if len(term.Procs) == 0 && d.detail.loadingMem {
										mutedText(m.HostDetailLoading(), style.Padding(0, 0, 0, 24))
									}
									for i, pr := range term.Procs {
										name := pr.Name
										if pr.Count > 1 {
											name = fmt.Sprintf("%s ×%d", pr.Name, pr.Count)
										}
										row := ui.Row().Key(fmt.Sprintf("dm-p-%s-%d", term.ID, i)).Style(style.Padding(0, 6, 0, 24), style.Gap(8), style.Align(style.Center)).Children(func() {
											mutedText(name, style.Font(monoFont), style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"))
											mutedText(mb(pr.KB), style.FontFeatures("tnum"), style.NoShrink(true))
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
				hostMutedNote(m.HostResTruncated())
			}
		}
	})
}

func hostDetailKV(label, value string, mono bool) {
	ui.Row().Style(style.Gap(8), style.Align(style.Start)).Children(func() {
		mutedText(label, style.Width(sz(88)), style.NoShrink(true))
		v := smallText(value, style.Palette.Text, style.Grow(1), style.Shrink(1))
		if mono {
			v.Style(style.Font(monoFont), style.FontFeatures("tnum"))
		}
	})
}

func (a *app) hostDetailCopyRow(d *hostDialogState, key, label, value string) {
	c := ui.Current()
	m := L()
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		mutedText(label, style.Width(sz(88)), style.NoShrink(true))
		smallText(value, style.Palette.Text, style.Font(monoFont), style.Grow(1), style.Shrink(1))
		tip := m.CommonCopyPath()
		if d.detail.copiedKey == key && time.Since(d.detail.copiedAt) < 2*time.Second {
			tip = m.HostDetailCopied()
		}
		pressable(iconButtonSized(iconCopy, tip, compactBox(), smallIcon())).OnClick(func() {
			c.WriteClipboard(value)
			d.detail.copiedKey, d.detail.copiedAt = key, time.Now()
			if d.detail.copyCancel != nil {
				d.detail.copyCancel()
			}
			d.detail.copyCancel = afterUI(2*time.Second, func() {
				d.detail.copyCancel = nil
				a.markDirty()
			})
			a.markDirty()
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
