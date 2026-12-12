package app

import (
	"context"
	"errors"
	"image"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/errtext"
	"posse/internal/mobile"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/internal/tslink"
	"posse/locales"
)

const (
	hostMobilePoll          = 5 * time.Second
	hostMobileTailscalePoll = 15 * time.Second
	hostMobileRelayPoll     = 30 * time.Second
)

type hostMobileState struct {
	ctx          context.Context
	cancel       context.CancelFunc
	seq          uint64
	liveKey      string
	loading      bool
	pairLoading  bool
	loadedAt     time.Time
	unsupported  bool
	pairFetched  bool // 当前 liveKey 是否已完成过首次取码（例行轮询绝不触发写操作 mobile.pair）
	pairErr      string
	devErr       string
	removeNotice string
	url          string
	code         string
	endpoint     string
	pairAddr     string // 当前二维码对应的地址草稿，地址切换失败时不混显旧码
	qr           *ui.Bitmap
	locals       []string
	addr         string // 当前选中的目标配对地址（空为自动）
	custom       string // 自定义地址输入框草稿
	devices      []client.MobileDevice
	removingID   string
	copiedAt     time.Time
	tsLoaded     bool
	tsAt         time.Time
	ts           tslink.Status
	relayLoaded  bool
	relayAt      time.Time
	relay        client.RelayStatusResult
}

func (a *app) cancelHostMobile() {
	owner := a.windowOwner()
	m := &owner.hostDlg.mobile
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.ctx = nil
	m.seq++
	m.loading = false
	m.pairLoading = false
	m.pairFetched = false
	// 关闭或切离时连同二维码和配对凭据一起清理，避免凭据滞留对话框内存状态。
	m.url = ""
	m.code = ""
	m.endpoint = ""
	m.pairAddr = ""
	m.qr = nil
}

func hostMobileLiveKey(hostID string, target *app) string {
	base := detailLiveKey(hostID, target)
	if base == "" {
		return ""
	}
	controlled := target.host != nil && target.host.snapshot().Controlled
	if controlled {
		return base + "|ctrl"
	}
	return base + "|view"
}

// refreshHostMobile 拉取目标远端主机的手机配对信息。
// 例行轮询（poll=true）严格只读（mobile.devices + 定时刷新 tailscale/relay），绝不发写操作 mobile.pair；
// 仅在显式请求（首次进入控制态、换一个码、切换地址、重试）时由控制端调用 mobile.pair。
func (a *app) refreshHostMobile(owner *app, d *hostDialogState, rotate bool, poll bool) {
	target, isActive, connected := a.detailTargetView(owner, d.editing.ID)
	if !isActive || !connected || target == nil || target.upgrading.Load() {
		owner.cancelHostMobile()
		d.mobile.liveKey = ""
		return
	}
	r := target.request()
	if r.client == nil {
		return
	}
	controlled := r.snapshot.Controlled
	liveKey := hostMobileLiveKey(d.editing.ID, target)
	prevLiveKey := d.mobile.liveKey

	if d.mobile.cancel != nil {
		d.mobile.cancel()
		d.mobile.cancel = nil
	}
	ctx, cancel := context.WithCancel(owner.windowContext())
	d.mobile.ctx = ctx
	d.mobile.cancel = cancel
	d.mobile.seq++
	seq := d.mobile.seq
	gen := d.gen
	hostID := d.editing.ID
	d.mobile.liveKey = liveKey
	d.mobile.loading = true

	if prevLiveKey != liveKey {
		d.mobile.unsupported = false
		d.mobile.pairFetched = false
		d.mobile.pairErr = ""
		d.mobile.devErr = ""
		d.mobile.removeNotice = ""
		d.mobile.url = ""
		d.mobile.code = ""
		d.mobile.endpoint = ""
		d.mobile.pairAddr = ""
		d.mobile.qr = nil
		d.mobile.locals = nil
		d.mobile.devices = nil
		d.mobile.tsLoaded = false
		d.mobile.tsAt = time.Time{}
		d.mobile.relayLoaded = false
		d.mobile.relayAt = time.Time{}
	} else if !poll {
		d.mobile.pairErr = ""
		d.mobile.devErr = ""
		d.mobile.removeNotice = ""
	}

	// 在 UI 线程一次性快照全部输入，后台 goroutine 绝不触碰任何可变对话框字段（避免数据竞争）。
	fetchPair := controlled && (!poll || !d.mobile.pairFetched)
	addr := strings.TrimSpace(d.mobile.addr)
	localHome := owner.home
	now := time.Now()
	needTS := !poll || !d.mobile.tsLoaded || now.Sub(d.mobile.tsAt) >= hostMobileTailscalePoll
	needRelay := !poll || !d.mobile.relayLoaded || now.Sub(d.mobile.relayAt) >= hostMobileRelayPoll
	if fetchPair {
		d.mobile.pairLoading = true
		// 显式轮换或切换目标地址时立即清空旧二维码与旧凭据，避免与报错并存误导用户。
		if rotate || d.mobile.pairAddr != addr {
			d.mobile.url = ""
			d.mobile.code = ""
			d.mobile.endpoint = ""
			d.mobile.pairAddr = ""
			d.mobile.qr = nil
		}
	}

	go func() {
		qctx, qcancel := context.WithTimeout(ctx, 10*time.Second)
		defer qcancel()

		var pairInfo client.MobilePairResult
		var pairErr error
		var img *image.RGBA
		if fetchPair {
			pairInfo, pairErr = r.client.MobilePair(qctx, rotate, addr)
			if pairErr == nil && pairInfo.URL != "" {
				img, pairErr = qrImage(pairInfo.URL)
			}
		}

		devices, devErr := r.client.MobileDevices(qctx)

		var tsSt tslink.Status
		var tsOK bool
		if needTS {
			tctx, tcancel := context.WithTimeout(qctx, 4*time.Second)
			if st, err := r.client.TailscaleStatus(tctx); err == nil {
				tsSt, tsOK = st, true
			}
			tcancel()
		}
		var relaySt client.RelayStatusResult
		var relayOK bool
		if needRelay {
			rctx, rcancel := context.WithTimeout(qctx, 4*time.Second)
			if st, err := r.client.RelayStatus(rctx); err == nil {
				relaySt, relayOK = st, true
			}
			rcancel()
		}

		doneAt := time.Now()
		owner.update(func() {
			if !owner.hostDlg.open || owner.hostDlg.gen != gen || owner.hostDlg.editing.ID != hostID ||
				owner.hostDlg.mobile.seq != seq || owner.hostDlg.mobile.liveKey != liveKey ||
				ctx.Err() != nil || !r.current() || target.upgrading.Load() {
				return
			}
			ms := &owner.hostDlg.mobile
			ms.loading = false
			ms.pairLoading = false
			ms.loadedAt = doneAt
			if tsOK {
				ms.ts = tsSt
				ms.tsLoaded = true
				ms.tsAt = doneAt
			}
			if relayOK {
				ms.relay = relaySt
				ms.relayLoaded = true
				ms.relayAt = doneAt
			}

			var pairRPC, devRPC *rpc.Error
			if (pairErr != nil && errors.As(pairErr, &pairRPC) && pairRPC.Code == rpc.CodeUnknown) ||
				(devErr != nil && errors.As(devErr, &devRPC) && devRPC.Code == rpc.CodeUnknown) {
				ms.unsupported = true
				ms.pairErr = ""
				ms.devErr = ""
				ms.url, ms.code, ms.endpoint, ms.pairAddr, ms.qr = "", "", "", "", nil
				return
			}

			ms.unsupported = false
			if devErr != nil {
				if !poll {
					ms.devErr = errtext.Text(devErr)
				}
			} else {
				ms.devErr = ""
				ms.devices = devices
			}

			if fetchPair {
				ms.pairFetched = true
				if pairErr != nil {
					ms.pairErr = errtext.Text(pairErr)
					ms.url, ms.code, ms.endpoint, ms.pairAddr, ms.qr = "", "", "", "", nil
					return
				}
				ms.pairErr = ""
				if ms.url != pairInfo.URL || ms.qr == nil {
					ms.qr = nil
					if img != nil && owner.hostDlg.tab == hostTabMobile {
						ms.qr = ui.NewBitmap(img)
					}
				}
				ms.url = pairInfo.URL
				ms.code = pairInfo.Code
				ms.endpoint = pairInfo.Endpoint
				ms.pairAddr = addr
				ms.locals = pairInfo.Locals
				if !poll && addr != "" && addr == strings.TrimSpace(ms.custom) {
					ms.custom = ""
				}
				// 仅在视图与会话代次均验证有效后，以真实连接快照持久化公钥映射，避免弹窗编辑草稿或失效会话写脏缓存。
				if pub := verifiedMobilePublicKey(pairInfo); pub != "" {
					connHost := target.connectedHost
					if connHost.ID != hostID {
						if saved, ok := owner.findSavedHost(hostID); ok {
							connHost = saved
						}
					}
					if connHost.ID == hostID {
						go func(home string, h remote.Host, key string) {
							_ = remote.SaveMobileKey(home, h, key)
						}(localHome, connHost, pub)
					}
				}
			}
		})
	}()
}

func verifiedMobilePublicKey(info client.MobilePairResult) string {
	codePub := remote.PublicKeyFromOfferCode(info.Code)
	topPub := strings.TrimSpace(info.PublicKey)
	if topPub != "" {
		if !remote.ValidMobilePublicKey(topPub) {
			return ""
		}
		if codePub != "" && codePub != topPub {
			return ""
		}
		return topPub
	}
	if remote.ValidMobilePublicKey(codePub) {
		return codePub
	}
	return ""
}

// removeHostMobileDevice 在打开确认框前冻结主机、实例、控制代次与绑定原身份的请求快照，
// 防止确认期间发生切主机、重连或控制权交接后用新身份误提交旧解绑操作。
func (a *app) removeHostMobileDevice(owner *app, d *hostDialogState, target *app, dev client.MobileDevice) {
	if target == nil || target.upgrading.Load() {
		return
	}
	req := target.request()
	if req.client == nil || !req.snapshot.Controlled {
		return
	}
	hostID := d.editing.ID
	dlgGen := d.gen
	devID := dev.ID
	instID := req.snapshot.Desktop.InstanceID
	epoch := req.snapshot.Desktop.Epoch
	m := appL()

	a.confirm(m.MobileRemoveConfirm(dev.Name), m.MobileRemoveBody(), m.CommonRemove(), func() {
		owner.update(func() {
			if !owner.hostDlg.open || owner.hostDlg.gen != dlgGen ||
				owner.hostDlg.tab != hostTabMobile || owner.hostDlg.editing.ID != hostID {
				return
			}
			if target.upgrading.Load() || !req.current() {
				return
			}
			cur := target.host.snapshot()
			if !cur.Connected || !cur.Controlled || cur.Desktop.InstanceID != instID || cur.Desktop.Epoch != epoch {
				return
			}
			op, err := req.client.PrepareMobileRemoveDevice(devID)
			if err != nil {
				owner.hostDlg.mobile.devErr = errtext.Text(err)
				return
			}
			owner.hostDlg.mobile.removingID = devID
			owner.hostDlg.mobile.devErr = ""
			owner.hostDlg.mobile.removeNotice = ""

			go func() {
				winCtx := owner.windowContext()
				ctx, cancel := context.WithTimeout(winCtx, 10*time.Second)
				err := op.Execute(ctx, nil)
				cancel()

				var notice string
				if err != nil {
					var re *rpc.Error
					if errors.As(err, &re) && re.Code == rpc.CodeOutcomeUnknown {
						// 结果未知时按原 ref 查最终状态并刷新设备列表，绝不自动重发新序号。
						pollCtx, pollCancel := context.WithTimeout(winCtx, 6*time.Second)
						opSt, qerr := req.client.DesktopOperationStatus(pollCtx, op.Ref())
						pollCancel()
						if qerr == nil && opSt.State == "done" {
							if opSt.Error != nil {
								err = opSt.Error
							} else {
								err = nil
							}
						} else {
							err = nil
							notice = m.HostMobileRemoveOutcomeUnknown()
						}
					}
				}

				listCtx, listCancel := context.WithTimeout(winCtx, 8*time.Second)
				devices, devErr := req.client.MobileDevices(listCtx)
				listCancel()

				owner.update(func() {
					if !owner.hostDlg.open || owner.hostDlg.gen != dlgGen ||
						owner.hostDlg.editing.ID != hostID || !req.current() {
						return
					}
					ms := &owner.hostDlg.mobile
					if ms.removingID == devID {
						ms.removingID = ""
					}
					ms.removeNotice = notice
					if err != nil {
						ms.devErr = errtext.Text(err)
					} else if devErr != nil {
						ms.devErr = errtext.Text(devErr)
					} else {
						ms.devErr = ""
					}
					if devErr == nil {
						ms.devices = devices
					}
				})
			}()
		})
	})
}

func (a *app) hostMobileTab(owner *app, d *hostDialogState) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	h := d.editing
	target, isActive, connected := a.detailTargetView(owner, h.ID)
	connState := owner.remoteHostConnState(h.ID)
	ms := &d.mobile

	// 热升级期间立即取消在途读取并冻结配对凭据；连接/控制权/实例变更时自动刷新；常规轮询只读。
	if isActive && connected && target != nil {
		if target.upgrading.Load() {
			if ms.liveKey != "" || ms.loading || ms.qr != nil || ms.code != "" {
				owner.cancelHostMobile()
				ms.liveKey = ""
			}
		} else {
			if key := hostMobileLiveKey(h.ID, target); key != "" && key != ms.liveKey {
				a.refreshHostMobile(owner, d, false, false)
			} else if !ms.loading && !ms.unsupported {
				if wait := hostMobilePoll - time.Since(ms.loadedAt); wait > 0 {
					// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
					c.After(wait)
				} else {
					a.refreshHostMobile(owner, d, false, true)
				}
			}
		}
	} else if ms.liveKey != "" {
		owner.cancelHostMobile()
		ms.liveKey = ""
	}

	// 顶部主机状态头（与概览一致）
	mono := "SH"
	if cands := monogramCandidates(h.Name); len(cands) > 0 {
		mono = cands[0]
	}
	// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("host-mobile-head").Style(s.Padding(12), s.Gap(12), s.Radius(rControl), s.Background(p.fill), s.Align(s.Center)).Children(func() {
		// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(s.Width(navigationBox()), s.Height(navigationBox()), s.NoShrink(true), s.Radius(rControl), s.Align(s.Center), s.Justify(s.Center), s.Background(p.tint)).Children(func() {
			a.hostTileGlyph(h, mono, s.Palette.Accent)
		})
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(h.Name).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Text), s.SingleLine(true), s.Ellipsis("…"))
			ui.Text(h.Target).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"))
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Padding(2, 0, 0, 0)).Children(func() {
				dotColor, statusLabel := a.hostDetailStatusDisplay(m, target, isActive, connState)
				// TODO(mygo 1.0): .Background(dotColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(s.Width(hostStatusDotInner()), s.Height(hostStatusDotInner()), s.Radius(full(hostStatusDotInner())), s.Background(dotColor), s.NoShrink(true))
				ui.Text(statusLabel).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
			})
		})
		a.hostOverviewPrimaryAction(owner, d, target, isActive, connected, connState)
	})

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !isActive {
		ui.Text(m.HostMobileInactiveNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
		return
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !connected || target == nil {
		if target == nil || !target.connecting {
			ui.Text(m.HostMobileDisconnectedNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
		}
		return
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ms.unsupported {
		hline()
		ui.Text(m.HostMobileLegacyNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
		return
	}

	upgrading := target.upgrading.Load()
	controlled := target.host != nil && target.host.snapshot().Controlled
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if upgrading {
		// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Text(m.HostUpgradeLockNote()).Style(s.FontSize(fsSmall), s.TextColor(p.honey), s.LineHeight(1.5))
	}

	// 一、扫码配对区（仅控制端可见写操作；查看端静默隐藏写入口不发写请求）
	hline()
	ui.Text(m.MobilePairTitle()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !controlled {
		ui.Text(m.HostMobileReadOnlyNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
	} else {
		ui.Row().Style(s.Gap(16), s.Align(s.Start)).Children(func() {
			qrSize := sz(168)
			imgSize := sz(156)
			ui.Box().Key("host-mobile-qr").Style(s.Width(qrSize), s.Height(qrSize), s.NoShrink(true), s.Radius(rCard), s.Background(white), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				switch {
				case ms.qr != nil:
					ui.Image(ms.qr).Style(s.Width(imgSize), s.Height(imgSize))
				case ms.pairLoading:
					ui.Text(m.MobileGenerating()).Style(s.FontSize(fsSmall), s.TextColor(qrMuted))
				}
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(8)).Children(func() {
				ui.Text(m.HostMobilePairNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
				if ms.pairErr != "" {
					ui.Text(ms.pairErr).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.LineHeight(1.45))
				}
				if ms.endpoint != "" && ms.code != "" {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						copyLabel := m.MobileCopyCode()
						if time.Since(ms.copiedAt) < 1500*time.Millisecond {
							copyLabel = m.HostDetailCopied()
							// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
							c.After(1500*time.Millisecond - time.Since(ms.copiedAt))
						}
						// TODO(mygo 1.0): this handler changes ms.copiedAt, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						pressable(textButton(copyLabel)).OnClick(func() {
							c.WriteClipboard(ms.code)
							ms.copiedAt = time.Now()
						})
						rotateDisabled := ms.pairLoading || upgrading
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if pressable(textButton(m.MobileNewCode()).Disabled(rotateDisabled)).Clicked() && !rotateDisabled {
							a.refreshHostMobile(owner, d, true, false)
						}
					})
				} else if !ms.pairLoading && !upgrading {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						pressable(textButton(m.HostMobileRetryPair())).OnClick(func() {
							a.refreshHostMobile(owner, d, false, false)
						})
					})
				}
				// 目标主机地址选择（只列目标主机检测到的 IP 与运行中的内置 TS IP，不混入本机 Mac IP）
				a.hostMobileAddressPicker(owner, d, upgrading)
			})
		})
	}

	// 二、外网连接状态摘要（内置 Tailscale / 外网中转只读概览）
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ms.tsLoaded || ms.relayLoaded {
		hline()
		ui.Text(m.HostMobileReachabilityTitle()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
		ui.Column().Style(s.Gap(6)).Children(func() {
			if ms.tsLoaded {
				tsText := hostMobileTailscaleSummary(m, ms.ts)
				hostDetailKV(m.TailscaleTitle(), tsText, ms.ts.IP != "")
			}
			if ms.relayLoaded {
				relayText := hostMobileRelaySummary(m, ms.relay)
				hostDetailKV(m.RelayTitle(), relayText, false)
			}
		})
	}

	// 三、已配对手机列表
	hline()
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Text(m.MobilePairedTitle()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted), s.Grow(1))
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(ms.devices) > 0 {
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(strconv.Itoa(len(ms.devices))).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(p.faint))
		}
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ms.devErr != "" {
		ui.Text(ms.devErr).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.LineHeight(1.45))
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ms.removeNotice != "" {
		// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Text(ms.removeNotice).Style(s.FontSize(fsSmall), s.TextColor(p.honey), s.LineHeight(1.45))
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(ms.devices) == 0 {
		if ms.loading && ms.loadedAt.IsZero() {
			ui.Text(m.HostDetailLoading()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
		} else if ms.devErr == "" {
			ui.Text(m.MobileNoDevices()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
		}
		return
	}
	devs := slices.Clone(ms.devices)
	slices.SortStableFunc(devs, func(x, y client.MobileDevice) int { return y.LastSeen.Compare(x.LastSeen) })
	ui.Column().Style(s.Gap(4)).Children(func() {
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, dev := range devs {
			dev := dev
			// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Key("host-mobile-dev-"+dev.ID).Style(s.Padding(8, 12), s.Gap(8), s.Radius(rRow), s.Background(p.fill), s.Align(s.Center)).Children(func() {
				dotColor := p.faint
				if dev.Online {
					dotColor = p.sage
				}
				// TODO(mygo 1.0): .Background(dotColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(s.Width(hostStatusDotInner()), s.Height(hostStatusDotInner()), s.Radius(full(hostStatusDotInner())), s.Background(dotColor), s.NoShrink(true))
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(dev.Name).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Text), s.SingleLine(true), s.Ellipsis("…"))
					date := m.AppDate(dev.PairedAt.Local())
					sub := m.MobilePairedOn(date)
					if dev.Links > 1 {
						sub = m.MobilePairedOnLinks(date, dev.Links)
					}
					ui.Text(sub).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"))
				})
				if dev.Online {
					ui.Text(m.MobileConnected()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent), s.NoShrink(true))
				} else if !dev.LastSeen.IsZero() {
					ui.Text(m.MobileLastSeen(agoInline(m, dev.LastSeen))).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
				}
				if controlled {
					rmDisabled := upgrading || ms.removingID == dev.ID
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(textButton(m.CommonRemove()).Disabled(rmDisabled)).Clicked() && !rmDisabled {
						a.removeHostMobileDevice(owner, d, target, dev)
					}
				}
			})
		}
	})
}

func (a *app) hostMobileAddressPicker(owner *app, d *hostDialogState, upgrading bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ms := &d.mobile
	labels := []string{m.MobileAddressAuto()}
	addrs := []string{""}
	for _, ip := range ms.locals {
		label := m.MobileAddressLAN(ip)
		if mobile.IsTailscale(ip) {
			label = m.MobileAddressTailscale(ip)
		}
		labels, addrs = append(labels, label), append(addrs, ip)
	}
	if ms.tsLoaded && ms.ts.State == tslink.StateRunning {
		if ip := strings.TrimSpace(ms.ts.IP); ip != "" && !slices.Contains(addrs, ip) {
			labels, addrs = append(labels, m.MobileAddressTailscale(ip)), append(addrs, ip)
		}
	}
	if ms.addr != "" && !slices.Contains(addrs, ms.addr) {
		labels, addrs = append(labels, ms.addr), append(addrs, ms.addr)
	}
	curIdx := slices.Index(addrs, ms.addr)
	if curIdx < 0 {
		curIdx = 0
	}
	cur := labels[curIdx]
	sel := cur

	ui.Column().Style(s.Gap(6)).Children(func() {
		ui.Text(m.HostMobileAddressTitle()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
		ui.Box().Children(func() {
			// TODO(mygo 1.0): ui.Select takes a signal in 1.0, not a pointer: keep sel in a *ui.Signal and pass it
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Select(&sel, labels).Key("host-mobile-addr-select").Disabled(upgrading).Changed() && sel != cur && !upgrading {
				idx := slices.Index(labels, sel)
				if idx >= 0 {
					ms.addr = addrs[idx]
					a.refreshHostMobile(owner, d, false, false)
				}
			}
		})
		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				inp := fieldInput(&ms.custom, m.HostMobileAddressCustom())
				// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
				if inp.Submitted() && strings.TrimSpace(ms.custom) != "" && !upgrading {
					ms.addr = strings.TrimSpace(ms.custom)
					a.refreshHostMobile(owner, d, false, false)
				}
			})
			useDisabled := upgrading || strings.TrimSpace(ms.custom) == ""
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if pressable(textButton(m.MobileUse()).Disabled(useDisabled)).Clicked() && !useDisabled {
				ms.addr = strings.TrimSpace(ms.custom)
				a.refreshHostMobile(owner, d, false, false)
			}
		})
	})
}

func hostMobileTailscaleSummary(m locales.Messages, st tslink.Status) string {
	if st.State == tslink.StateRunning {
		if ip := strings.TrimSpace(st.IP); ip != "" {
			return ip
		}
	}
	if info, ok := tailscaleStates[st.State]; ok {
		return info.label(m)
	}
	return m.HostMobileDisabled()
}

func hostMobileRelaySummary(m locales.Messages, st client.RelayStatusResult) string {
	if !st.Configured {
		return m.HostMobileDisabled()
	}
	if info, ok := relayStates[st.State]; ok {
		return info.label(m)
	}
	return m.RelayUnreachable()
}
