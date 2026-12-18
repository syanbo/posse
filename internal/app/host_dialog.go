package app

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/daemon"
	"posse/internal/errtext"
	"posse/internal/mquic"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/internal/tslink"
	"posse/internal/winkfold"
	"posse/locales"
)

type hostDialogState struct {
	open         bool
	gen          uint64
	tab          int         // hostTabOverview / hostTabMobile / hostTabSettings（仅编辑已有主机时有效）
	editing      remote.Host // ID 为空表示添加
	transport    string      // remote.TransportSSH 或 remote.TransportDirect
	target       string
	directAddr   string
	tailscaleIP  string
	peerFP       string
	localFP      string
	name         string
	icon         string
	iconImage    string
	avatar       string
	avatarPicker winkfoldPickerState
	pickingIcon  bool
	user         string
	port         string
	home         string
	exe          string
	nameTouched  bool
	portAuto     bool // 端口由粘贴的 ssh 命令自动填入，替换目标时自动清理
	advanced     bool
	submitted    bool
	saving       bool
	hints        []string
	fieldErr     map[string]string
	err          string
	aliases      []remote.Alias
	aliasesDone  bool
	tsPeers      []tslink.PeerInfo
	mdnsServices []remote.MDNSService
	mdnsScanning bool
	overviewH    float32 // 概览页签的滚动区高度，供其余页签对齐以避免切换抖动
	lastTab      int
	tabScroll    [3]*ui.ScrollState
	detail       hostDetailState
	mobile       hostMobileState
}

func (a *app) openHostDialog(editing remote.Host) {
	a.openHostDialogTab(editing, hostTabSettings)
}

func (a *app) openHostDetails(h remote.Host) {
	a.openHostDialogTab(h, hostTabOverview)
}

func (a *app) openHostDialogTab(editing remote.Host, tab int) {
	owner := a.windowOwner()
	if owner.hostDlg.open {
		owner.dropHostIconFile(owner.hostDlg.iconImage, owner.hostDlg.editing.IconImage)
	}
	owner.cancelHostDetails()
	owner.loadHostMenu()
	d := &owner.hostDlg
	nextGen := d.gen + 1
	if editing.ID == "" {
		tab = hostTabSettings
	}
	*d = hostDialogState{
		open:        true,
		gen:         nextGen,
		tab:         tab,
		editing:     editing,
		transport:   editing.EffectiveTransport(),
		target:      editing.Target,
		directAddr:  editing.DirectAddr,
		tailscaleIP: editing.TailscaleIP,
		peerFP:      editing.PeerFingerprint,
		name:        editing.Name,
		icon:        editing.Icon,
		iconImage:   editing.IconImage,
		avatar:      editing.Avatar,
		user:        editing.User,
		home:        editing.Home,
		exe:         editing.Executable,
		nameTouched: editing.ID != "",
		advanced:    editing.User != "" || editing.Port != 0 || editing.Home != "" || editing.Executable != "",
		fieldErr:    map[string]string{},
		lastTab:     -1,
	}
	if editing.Port != 0 {
		d.port = strconv.Itoa(editing.Port)
	}
	if editing.ID != "" {
		switch tab {
		case hostTabOverview:
			a.refreshHostDetails(owner, d)
		case hostTabMobile:
			a.refreshHostMobile(owner, d, false, false)
		}
	}
	go func(gen uint64, home string, isAdd bool) {
		homeDir, _ := os.UserHomeDir()
		aliases := remote.ConfigAliases(homeDir)
		var localFP string
		var tsPeers []tslink.PeerInfo
		if home != "" {
			sock := daemon.SocketPath(home)
			qctx, qcancel := context.WithTimeout(context.Background(), 2*time.Second)
			var ident struct {
				Fingerprint string `json:"fingerprint"`
			}
			if rpc.Call(qctx, sock, "direct.identity", nil, &ident) == nil {
				localFP = ident.Fingerprint
			}
			if isAdd {
				var peerResp struct {
					Peers []tslink.PeerInfo `json:"peers"`
				}
				if rpc.Call(qctx, sock, "tailscale.peers", map[string]any{"sameUserOnly": true}, &peerResp) == nil {
					if len(peerResp.Peers) > 6 {
						peerResp.Peers = peerResp.Peers[:6]
					}
					tsPeers = peerResp.Peers
				}
			}
			qcancel()
		}
		owner.update(func() {
			if owner.hostDlg.open && owner.hostDlg.gen == gen {
				owner.hostDlg.aliases = aliases
				owner.hostDlg.aliasesDone = true
				owner.hostDlg.localFP = localFP
				owner.hostDlg.tsPeers = tsPeers
				owner.markDirty()
			}
		})
	}(nextGen, owner.home, editing.ID == "")
	owner.markDirty()
}

func (a *app) hostDialog() {
	owner := a.windowOwner()
	if ui.InWindow() {
		c := ui.Current()
		if a.sigs.postCtx.Load() == nil {
			a.bindWindowCtx(c)
		}
		if owner != a && owner.sigs.postCtx.Load() == nil {
			owner.bindWindowCtx(c)
		}
	}
	d := &owner.hostDlg
	openSig := ui.NewSignal(d.open)
	ui.Watch(func() bool {
		a.sigs.track()
		return d.open
	}, func(on, _ bool) {
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	anchoredDialog(openSig, 0.06, func(panel ui.Element) {
		panel.Key("host-dialog")
		c := ui.Current()
		focusGen := ^uint64(0)
		addScroll := ui.NewScrollState()
		tabSig := ui.NewSignal(d.tab)
		formRev := ui.NewSignal(uint64(0))
		bumpForm := func() { formRev.Set(formRev.Peek() + 1) }
		ui.Watch(openSig.Get, func(on, prev bool) {
			if prev && !on {
				if d.saving {
					openSig.Set(true)
					return
				}
				if d.open {
					d.open = false
					owner.cancelHostDetails()
					owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
					a.markDirty()
				}
			}
		})
		ui.Watch(a.sigs.track, func(_, _ uint64) {
			if d.open && tabSig.Peek() != d.tab {
				tabSig.Set(d.tab)
			}
		})

		type hostShellKey struct {
			isEdit bool
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() hostShellKey {
			a.sigs.track()
			return hostShellKey{
				isEdit: d.editing.ID != "",
				theme:  curTheme(),
				locale: c.Locale(),
			}
		}, func(sk hostShellKey) {
			isEdit := sk.isEdit
			m := L()
			scrollMax := func() float32 {
				wh := c.Size().Get().Height
				if isEdit {
					return max(sz(160), min(wh-sz(260), sz(620)))
				}
				return max(sz(160), min(wh-sz(240), sz(560)))
			}
			editBodyHeight := func() float32 {
				return min(sz(520), scrollMax())
			}

			ui.Column().Style(s.Width(hostDialogWidth()), s.MaxWidth(s.Percent(100)), s.Gap(12), s.Shrink(1), s.MinHeight(0)).Children(func() {
				// 标题与顶部分段常驻：切 Tab 或表单变脏时不重建分段条，也不引起宽度与垂直位置抖动。
				ui.Text(func() string {
					a.sigs.track()
					tab := tabSig.Get()
					m := L()
					if !isEdit {
						return m.HostDialogAddTitle()
					}
					if tab == hostTabOverview || tab == hostTabMobile {
						return m.HostDialogDetailsTitle(d.editing.Name)
					}
					return m.HostDialogEditTitle(d.editing.Name)
				}).Style(s.FontSize(fsTitle), s.FontWeight(s.Weight(fwBold)), s.TextColor(s.Palette.Text), s.NoShrink(true))

				if isEdit {
					segmentedSigDynamic(
						tabSig,
						m.HostTabLabel(),
						false,
						[]func() string{
							func() string { return m.HostTabOverview() },
							func() string { return m.HostTabMobile() },
							func() string {
								a.sigs.track()
								formRev.Get()
								lbl := m.HostTabSettings()
								if a.hostDialogDirty(d) {
									return lbl + " *"
								}
								return lbl
							},
						},
						[]string{m.HostTabOverview(), m.HostTabMobile(), m.HostTabSettings() + " *"},
					).Key("host-dialog-tabs").OnChange(func() {
						d.tab = tabSig.Peek()
						switch d.tab {
						case hostTabOverview:
							owner.cancelHostMobile()
							d.mobile.liveKey = ""
							a.refreshHostDetails(owner, d)
						case hostTabMobile:
							owner.cancelHostDetails()
							a.refreshHostMobile(owner, d, false, false)
						default:
							owner.cancelHostDetails()
							d.mobile.liveKey = ""
						}
						a.markDirty()
					})
				}

				ui.Dynamic(func() {
					a.sigs.track()
					tab := tabSig.Get()
					_, p := curPalette()
					m := L()
					onOverview := isEdit && tab == hostTabOverview
					onMobile := isEdit && tab == hostTabMobile
					onInfoTab := onOverview || onMobile

					upgrading := isEdit && owner.isHostUpgrading(d.editing.ID)
					doSubmit := func() {
						live := isEdit && !onInfoTab && a.editingLiveConnectionChanged(d)
						if !d.saving && !(live && upgrading) {
							a.submitHostDialog(m, d, live)
							a.markDirty()
						}
					}
					closeDlg := func() {
						owner.cancelHostDetails()
						owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
						d.open = false
						openSig.Set(false)
					}
					revalidate := func() {
						if d.submitted {
							a.validateHostDialog(m, d)
						}
						bumpForm()
					}
					advField := func(label, placeholder, errKey string, val *string) {
						ui.Column().Style(s.Gap(4)).Children(func() {
							mutedText(label)
							in := fieldInput(val, placeholder).OnChange(revalidate)
							in.Element.Label(label)
							ui.Dynamic(func() {
								formRev.Get()
								if msg := d.fieldErr[errKey]; msg != "" {
									smallText(msg, s.Palette.Danger)
								}
							})
						})
					}

					// 滚动区向两边扩到弹窗内边距里，内容再缩回来：滚动条落在右边留白上，不压输入框和按钮；上下留 2px 防聚焦框被裁
					scroll := ui.ScrollView().Key("host-dialog-scroll").Style(s.Margin(0, -cardPad), s.Shrink(1), s.MinHeight(0))
					if isEdit {
						scrollSize := scroll.Size()
						ui.Watch(scrollSize.Get, func(cur, _ ui.Size) {
							if cur.Height > 0 {
								d.overviewH = cur.Height
							}
						})
						if tab >= 0 && tab < len(d.tabScroll) {
							if d.tabScroll[tab] == nil {
								d.tabScroll[tab] = ui.NewScrollState()
							}
							scroll.TrackScroll(d.tabScroll[tab])
						}
						d.lastTab = tab
						scroll.Style(s.Height(editBodyHeight))
					} else {
						scroll.TrackScroll(addScroll)
						scroll.Style(s.MaxHeight(scrollMax))
					}
					scroll.Children(func() {
						ui.Column().Style(s.Gap(12), s.Padding(2, cardPad)).Children(func() {
							if onOverview {
								a.hostOverviewTab(owner, d)
								return
							}
							if onMobile {
								a.hostMobileTab(owner, d)
								return
							}
							isDirect := d.transport == remote.TransportDirect
							transportIdx := 0
							if isDirect {
								transportIdx = 1
							}
							transportSig := ui.NewSignal(transportIdx)
							ui.Column().Style(s.Gap(4)).Children(func() {
								hostSectionTitle(m.HostTransportLabel())
								segmentedSig(transportSig, m.HostTransportLabel(), m.HostTransportSSH(), m.HostTransportDirect()).Key("host-transport").OnChange(func() {
									if transportSig.Peek() == 1 {
										d.transport = remote.TransportDirect
									} else {
										d.transport = remote.TransportSSH
									}
									d.fieldErr = map[string]string{}
									a.markDirty()
								})
							})
							targetSig := ptrSignal(&d.target, nil)
							directAddrSig := ptrSignal(&d.directAddr, nil)
							tsIPSig := ptrSignal(&d.tailscaleIP, nil)
							peerFPSig := ptrSignal(&d.peerFP, nil)
							nameSig := ptrSignal(&d.name, nil)
							portSig := ptrSignal(&d.port, nil)
							if isDirect {
								// 免 SSH 多流 QUIC 直连地址与 Ed25519 指纹
								ui.Column().Style(s.Gap(8)).Children(func() {
									ui.Column().Style(s.Gap(4)).Children(func() {
										hostSectionTitle(m.HostFieldDirectAddr())
										inp := fieldInputSig(directAddrSig, m.HostFieldDirectAddrPlaceholder()).OnChange(func() {
											d.directAddr = directAddrSig.Peek()
											if !d.nameTouched && d.directAddr != "" {
												if hostPart, _, err := net.SplitHostPort(strings.TrimSpace(d.directAddr)); err == nil && hostPart != "" {
													d.name = remote.DeriveName(hostPart)
													nameSig.Set(d.name)
												}
											}
											revalidate()
										}).OnSubmit(doSubmit)
										inp.Element.Key("host-direct-addr").Label(m.HostFieldDirectAddr())
										ui.Dynamic(func() {
											formRev.Get()
											if msg := d.fieldErr["directAddr"]; msg != "" {
												smallText(msg, s.Palette.Danger)
											}
										})
									})
									ui.Column().Style(s.Gap(4)).Children(func() {
										hostSectionTitle(m.HostFieldTailscaleIP())
										inp := fieldInputSig(tsIPSig, m.HostFieldTailscaleIPPlaceholder()).OnChange(func() {
											d.tailscaleIP = tsIPSig.Peek()
											revalidate()
										}).OnSubmit(doSubmit)
										inp.Element.Key("host-ts-ip").Label(m.HostFieldTailscaleIP())
										ui.Dynamic(func() {
											formRev.Get()
											if msg := d.fieldErr["tailscaleIP"]; msg != "" {
												smallText(msg, s.Palette.Danger)
											}
										})
									})
									ui.Column().Style(s.Gap(4)).Children(func() {
										hostSectionTitle(m.HostFieldPeerFingerprint())
										inp := fieldInputSig(peerFPSig, m.HostFieldPeerFingerprintPlaceholder()).OnChange(func() {
											d.peerFP = peerFPSig.Peek()
											revalidate()
										}).OnSubmit(doSubmit)
										inp.Element.Key("host-peer-fp").Label(m.HostFieldPeerFingerprint())
										if d.localFP != "" {
											ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
												mutedText(m.HostLocalFingerprintNote(d.localFP), s.Font(monoFont), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
												pressable(textButton(m.DirectCardCopyFP())).OnClick(func() {
													c.WriteClipboard(d.localFP)
												})
											})
										}
										ui.Dynamic(func() {
											formRev.Get()
											if msg := d.fieldErr["peerFP"]; msg != "" {
												smallText(msg, s.Palette.Danger)
											}
										})
									})
									// 按需局域网 mDNS 扫描（默认关闭，仅用户显式点击时触发）
									if !isEdit {
										ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
											scanLbl := m.HostMDNSScan()
											if d.mdnsScanning {
												scanLbl = m.HostMDNSScanning()
											}
											pressable(textButton(scanLbl).Disabled(d.mdnsScanning)).OnClick(func() {
												if d.mdnsScanning || owner.home == "" {
													return
												}
												d.mdnsScanning = true
												gen := d.gen
												a.markDirty()
												go func() {
													bctx, bcancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
													defer bcancel()
													var resp struct {
														Services []remote.MDNSService `json:"services"`
													}
													_ = rpc.Call(bctx, daemon.SocketPath(owner.home), "direct.mdns.browse", map[string]any{"timeoutMs": 1500}, &resp)
													owner.update(func() {
														if owner.hostDlg.open && owner.hostDlg.gen == gen {
															owner.hostDlg.mdnsScanning = false
															owner.hostDlg.mdnsServices = resp.Services
															owner.markDirty()
														}
													})
												}()
											})
										})
										if len(d.mdnsServices) > 0 {
											ui.Column().Style(s.Gap(4)).Children(func() {
												mutedText(m.HostMDNSFound())
												for _, svc := range d.mdnsServices {
													svc := svc
													ep := ""
													if len(svc.Addrs) > 0 {
														ep = fmt.Sprintf("%s:%d", svc.Addrs[0], svc.Port)
													} else if svc.Host != "" {
														ep = fmt.Sprintf("%s:%d", svc.Host, svc.Port)
													}
													if ep == "" {
														continue
													}
													row := ui.Row().Key("mdns-svc-"+svc.AnonID).Style(
														s.Height(sz(28)), s.Padding(0, 8), s.Gap(8), s.Radius(rRow),
														s.Align(s.Center), s.Background(s.Transparent),
														s.Hover(s.Background(p.wash)), hoverColorTransition,
													).Role(ui.RoleButton).Label(ep)
													row.Children(func() {
														styledIcon(iconWifi, smallIcon(), s.Palette.TextMuted)
														bodyText(svc.Instance, s.TextColor(s.Palette.Text), s.SingleLine(true), s.NoShrink(true))
														mutedText(ep, s.Font(monoFont), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
													})
													row.OnClick(func() {
														d.directAddr = ep
														directAddrSig.Set(ep)
														if !d.nameTouched {
															d.name = cmp.Or(svc.Host, svc.Instance)
															nameSig.Set(d.name)
														}
														revalidate()
													})
												}
											})
										}
									}
								})
							} else {
								// SSH 目标
								ui.Column().Style(s.Gap(4)).Children(func() {
									hostSectionTitle(m.HostFieldTarget())
									inp := fieldInputSig(targetSig, m.HostFieldTargetPlaceholder()).OnChange(func() {
										d.target = targetSig.Peek()
										prevAdv := d.advanced
										a.onHostTargetChanged(m, d)
										if targetSig.Peek() != d.target {
											targetSig.Set(d.target)
										}
										if nameSig.Peek() != d.name {
											nameSig.Set(d.name)
										}
										if portSig.Peek() != d.port {
											portSig.Set(d.port)
										}
										if d.advanced != prevAdv {
											a.markDirty()
										} else {
											bumpForm()
										}
									}).OnSubmit(doSubmit)
									inp.Element.Key("host-target").Label(m.HostFieldTarget())
									if focusGen != d.gen {
										focusGen = d.gen
										inp.Element.AutoFocus()
									}
									ui.Dynamic(func() {
										formRev.Get()
										if msg := d.fieldErr["target"]; msg != "" {
											smallText(msg, s.Palette.Danger)
										} else {
											for _, hint := range d.hints {
												mutedText(hint)
											}
											if dup := a.duplicateEndpointName(d); dup != "" {
												mutedText(m.HostDuplicateEndpoint(dup))
											}
										}
									})
								})
							}

							// Tailnet 同账号候选设备（仅添加时显示，不将 RouteUnknown 误标为 DERP）
							if !isEdit && len(d.tsPeers) > 0 {
								ui.Column().Style(s.Gap(4)).Children(func() {
									mutedText(m.HostTailnetPeers())
									ui.Column().Style(s.Gap(2)).Children(func() {
										for _, peer := range d.tsPeers {
											peer := peer
											label := cmp.Or(peer.HostName, peer.IP)
											row := ui.Row().Key("ts-peer-"+peer.ID).Style(
												s.Height(sz(28)), s.Padding(0, 8), s.Gap(8), s.Radius(rRow),
												s.Align(s.Center), s.Background(s.Transparent),
												s.Hover(s.Background(p.wash)), hoverColorTransition,
											).Role(ui.RoleButton).Label(label)
											row.Children(func() {
												styledIcon(iconHost, smallIcon(), s.Palette.TextMuted)
												bodyText(label, s.TextColor(s.Palette.Text), s.SingleLine(true), s.NoShrink(true))
												mutedText(peer.IP, s.Font(monoFont), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
											})
											row.OnClick(func() {
												if d.transport == remote.TransportDirect {
													d.tailscaleIP = peer.IP
													tsIPSig.Set(peer.IP)
												} else {
													d.target = peer.IP
													targetSig.Set(peer.IP)
												}
												if !d.nameTouched {
													d.name = label
													nameSig.Set(label)
												}
												revalidate()
											})
										}
									})
								})
							}

							// ~/.ssh/config 候选（仅添加 SSH 主机时显示，最多 6 条，按目标前缀筛选）
							if !isEdit && !isDirect {
								ui.Dynamic(func() {
									formRev.Get()
									filtered := filterAliases(d.aliases, d.target)
									if len(filtered) == 0 {
										return
									}
									ui.Column().Style(s.Gap(4)).Children(func() {
										mutedText(m.HostSshConfig())
										ui.Column().Style(s.Gap(2)).Children(func() {
											for _, al := range filtered {
												al := al
												row := ui.Row().Key("ssh-alias-"+al.Name).Style(
													s.Height(sz(28)),
													s.Padding(0, 8),
													s.Gap(8),
													s.Radius(rRow),
													s.Align(s.Center),
													s.Background(s.Transparent),
													s.Hover(s.Background(p.wash)),
													hoverColorTransition,
												).Role(ui.RoleButton).Label(al.Name)
												row.Children(func() {
													styledIcon(iconHost, smallIcon(), s.Palette.TextMuted)
													bodyText(al.Name, s.TextColor(s.Palette.Text), s.SingleLine(true), s.NoShrink(true))
													if hint := al.Hint(); hint != "" {
														mutedText(hint, s.Font(monoFont), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
													}
												})
												row.OnClick(func() {
													d.target = al.Name
													d.hints = nil
													if d.portAuto {
														d.port, d.portAuto = "", false
													}
													if !d.nameTouched {
														d.name = remote.DeriveName(al.Name)
													}
													if targetSig.Peek() != d.target {
														targetSig.Set(d.target)
													}
													if nameSig.Peek() != d.name {
														nameSig.Set(d.name)
													}
													if portSig.Peek() != d.port {
														portSig.Set(d.port)
													}
													revalidate()
												})
											}
										})
									})
								})
							}

							// 名称
							ui.Column().Style(s.Gap(4)).Children(func() {
								hostSectionTitle(m.HostFieldName())
								inp := fieldInputSig(nameSig, remote.DeriveName(d.target)).OnChange(func() {
									d.name = nameSig.Peek()
									d.nameTouched = strings.TrimSpace(d.name) != ""
									revalidate()
								}).OnSubmit(doSubmit)
								inp.Element.Key("host-name").Label(m.HostFieldName())
								ui.Dynamic(func() {
									formRev.Get()
									if msg := d.fieldErr["name"]; msg != "" {
										smallText(msg, s.Palette.Danger)
									}
								})
							})

							// 图标（自定义 Emoji/文字、内置头像或图片，留空则按主机 ID 自动分配内置头像）
							ui.Column().Style(s.Gap(6)).Children(func() {
								hostSectionTitle(m.HostFieldIcon())
								curRef := func() string {
									if strings.TrimSpace(d.icon) == "" && d.iconImage == "" {
										return d.avatar
									}
									return ""
								}
								selectAvatar := func(ref string) {
									owner.dropHostIconFile(d.iconImage, d.editing.IconImage)
									d.icon, d.iconImage = "", ""
									d.avatar = ref
									a.markDirty()
								}
								ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
									winkfoldClickablePreview("host-icon-preview-btn", rControl, m.AvatarPresetChoose(), d.saving, func() {
										d.avatarPicker.toggle(curRef(), winkfold.DefaultPackHost)
										a.markDirty()
									}, func() {
										ui.Box().Key("host-icon-preview").Style(s.Width(navigationBox()), s.Height(navigationBox()), s.NoShrink(true), s.Radius(rControl), s.Align(s.Center), s.Justify(s.Center), s.Background(p.tint), s.BorderWidth(hairline), s.BorderColor(s.Palette.Accent)).Children(func() {
											ui.Dynamic(func() {
												formRev.Get()
												draftHost, _, _ := a.buildHostFromDialog(d)
												previewMono := "SH"
												if cands := monogramCandidates(draftHost.Name); len(cands) > 0 {
													previewMono = cands[0]
												}
												a.hostTileGlyph(draftHost, previewMono, s.Palette.Accent)
											})
										})
									})
									ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
										inp := fieldInput(&d.icon, m.ProjectIconTextPlaceholder()).OnChange(bumpForm).OnSubmit(doSubmit)
										inp.Element.Key("host-icon").Label(m.HostFieldIcon())
									})
								})
								pickLabel := m.ProjectIconChooseImage()
								if d.pickingIcon {
									pickLabel = m.ProjectIconChoosing()
								}
								ui.Dynamic(func() {
									formRev.Get()
									draftHost, _, _ := a.buildHostFromDialog(d)
									winkfoldActionBar(winkfoldActionOpts{
										key:         "host-icon",
										picker:      &d.avatarPicker,
										currentRef:  curRef(),
										defaultPack: winkfold.DefaultPackHost,
										pickLabel:   pickLabel,
										picking:     d.pickingIcon,
										disabled:    d.saving,
										hasCustom:   strings.TrimSpace(d.icon) != "" || d.iconImage != "" || d.avatar != "",
										resetLabel:  m.CommonResetToDefault(),
										onRandom:    selectAvatar,
										onPickImage: func() {
											d.pickingIcon = true
											a.markDirty()
											go a.pickHostIcon(m, owner.home, d.gen, draftHost.Name)
										},
										onReset: func() { selectAvatar("") },
									})
								})
								winkfoldPickerPanel("host-icon-wf", &d.avatarPicker, curRef(), winkfold.DefaultPackHost, false, selectAvatar)
							})

							// 折叠高级设置
							ui.Column().Style(s.Gap(8)).Children(func() {
								hline()
								chev := iconChevron
								if d.advanced {
									chev = iconDown
								}
								toggle := ui.Row().Key("host-advanced-toggle").Style(
									s.Height(sz(24)),
									s.Padding(0, 4),
									s.Margin(0, 0, 0, -4),
									s.Gap(6),
									s.Radius(rSmall),
									s.Align(s.Center),
									s.AlignSelf(s.Start),
									s.Background(s.Transparent),
									s.Hover(s.Background(p.wash)),
									hoverColorTransition,
								).Role(ui.RoleButton).Label(m.HostAdvanced())
								toggle.Children(func() {
									styledIcon(chev, fsSmall, s.Palette.TextMuted)
									mutedText(m.HostAdvanced(), s.SingleLine(true))
								})
								toggle.OnClick(func() {
									d.advanced = !d.advanced
									a.markDirty()
								})
								if d.advanced {
									ui.Column().Style(s.Gap(8)).Children(func() {
										portPlaceholder := "22"
										if isDirect {
											portPlaceholder = "6788"
										}
										ui.Row().Style(s.Gap(8)).Children(func() {
											if !isDirect {
												ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
													mutedText(m.HostFieldUser())
													fieldInput(&d.user, "").OnChange(revalidate).Element.Label(m.HostFieldUser())
												})
											}
											ui.Column().Style(s.Width(sz(100)), s.NoShrink(true), s.Gap(4)).Children(func() {
												mutedText(m.HostFieldPort())
												fieldInputSig(portSig, portPlaceholder).OnChange(func() {
													d.port = portSig.Peek()
													d.portAuto = false
													revalidate()
												}).Element.Label(m.HostFieldPort())
											})
										})
										ui.Dynamic(func() {
											formRev.Get()
											for _, k := range []string{"user", "port"} {
												if msg := d.fieldErr[k]; msg != "" {
													smallText(msg, s.Palette.Danger)
												}
											}
										})
										advField(m.HostFieldHome(), "~/.posse", "home", &d.home)
										advField(m.HostFieldExecutable(), m.HostFieldExecutablePlaceholder(), "exe", &d.exe)
									})
								}
							})
						})
					})

					ui.Dynamic(func() {
						formRev.Get()
						reconnectLive := isEdit && !onInfoTab && a.editingLiveConnectionChanged(d)
						if reconnectLive && upgrading {
							smallText(m.HostUpgradeLockNote(), p.honey)
						} else if reconnectLive {
							mutedText(m.HostEditLiveNote())
						}
						if !onInfoTab && d.err != "" {
							smallText(d.err, s.Palette.Danger)
						}

						// 底部按钮行
						ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Padding(8, 0, 0, 0), s.NoShrink(true)).Children(func() {
							if isEdit {
								confirmButton(pressable(textButton(m.HostRemove()).Style(s.TextColor(s.Palette.Danger)).Disabled(d.saving || upgrading))).OnClick(func() {
									if d.saving || upgrading {
										return
									}
									editing := d.editing
									closeDlg()
									a.confirmRemoveHost(m, editing)
									a.markDirty()
								})
							}
							ui.Spacer()
							if onInfoTab {
								confirmButton(pressable(textButton(m.CommonClose()))).OnClick(func() {
									closeDlg()
									a.markDirty()
								})
								return
							}
							confirmButton(pressable(textButton(m.CommonCancel()).Disabled(d.saving))).OnClick(func() {
								if !d.saving {
									closeDlg()
									a.markDirty()
								}
							})
							primary := m.HostAddConnect()
							if isEdit {
								primary = m.CommonSave()
								if reconnectLive {
									primary = m.HostSaveReconnect()
								}
							}
							submitDisabled := d.saving || (reconnectLive && upgrading)
							confirmButton(pressable(accentButton(primary).Disabled(submitDisabled))).OnClick(func() {
								if !submitDisabled {
									doSubmit()
								}
							})
						})
					})
				})
			})
		})
	})
}

func (a *app) onHostTargetChanged(m locales.Messages, d *hostDialogState) {
	d.hints = nil
	if parsed, ignored, ok := remote.ParseSSHCommand(d.target); ok {
		d.target = parsed.Target
		if parsed.Port != 0 {
			d.port = strconv.Itoa(parsed.Port)
			d.portAuto = true
			d.advanced = true
			d.hints = append(d.hints, m.HostParsedPort(parsed.Port))
		} else if d.portAuto {
			d.port, d.portAuto = "", false
		}
		if len(ignored) > 0 {
			d.hints = append(d.hints, m.HostParsedIgnored(strings.Join(ignored, ", ")))
		}
	} else if d.portAuto {
		d.port, d.portAuto = "", false
	}
	if !d.nameTouched {
		d.name = remote.DeriveName(d.target)
	}
	if d.submitted {
		a.validateHostDialog(m, d)
	}
}

func (a *app) buildHostFromDialog(d *hostDialogState) (remote.Host, int, bool) {
	target := strings.TrimSpace(d.target)
	name := strings.TrimSpace(d.name)
	if name == "" {
		name = remote.DeriveName(target)
	}
	portVal := 0
	portOK := true
	if p := strings.TrimSpace(d.port); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			portOK = false
		} else {
			portVal = n
		}
	}
	iconText := strings.TrimSpace(d.icon)
	iconImg := ""
	avatar := ""
	if iconText == "" {
		iconImg = d.iconImage
		if iconImg == "" {
			avatar = d.avatar
		}
	}
	h := remote.Host{
		ID:              d.editing.ID,
		Name:            name,
		Target:          target,
		User:            strings.TrimSpace(d.user),
		Port:            portVal,
		Home:            strings.TrimSpace(d.home),
		Executable:      strings.TrimSpace(d.exe),
		Icon:            iconText,
		IconImage:       iconImg,
		Avatar:          avatar,
		DirectAddr:      strings.TrimSpace(d.directAddr),
		TailscaleIP:     strings.TrimSpace(d.tailscaleIP),
		PeerFingerprint: strings.ToLower(strings.TrimSpace(d.peerFP)),
		WoLMAC:          d.editing.WoLMAC,
		WoLSubnet:       d.editing.WoLSubnet,
		WoLRelayHost:    d.editing.WoLRelayHost,
	}
	if d.transport == remote.TransportDirect {
		h.Transport = remote.TransportDirect
		if h.Name == "" {
			if hostPart, _, err := net.SplitHostPort(h.DirectAddr); err == nil && hostPart != "" {
				h.Name = remote.DeriveName(hostPart)
			} else if h.TailscaleIP != "" {
				h.Name = h.TailscaleIP
			}
		}
	}
	return h, portVal, portOK
}

func (a *app) validateHostDialog(m locales.Messages, d *hostDialogState) (remote.Host, bool) {
	d.fieldErr = map[string]string{}
	d.err = ""
	h, _, portOK := a.buildHostFromDialog(d)
	if h.EffectiveTransport() == remote.TransportDirect {
		if !mquic.ValidFingerprint(h.PeerFingerprint) {
			d.fieldErr["peerFP"] = m.HostErrPeerFingerprintRequired()
		}
		if h.DirectAddr == "" && h.TailscaleIP == "" {
			d.fieldErr["directAddr"] = m.HostErrDirectAddrRequired()
		}
		if h.DirectAddr != "" {
			hostPart, portStr, err := net.SplitHostPort(h.DirectAddr)
			pNum, perr := strconv.Atoi(portStr)
			if err != nil || strings.TrimSpace(hostPart) == "" || perr != nil || pNum < 1 || pNum > 65535 {
				d.fieldErr["directAddr"] = m.HostErrDirectAddrInvalid()
			}
		}
		if h.TailscaleIP != "" && net.ParseIP(h.TailscaleIP) == nil {
			d.fieldErr["tailscaleIP"] = m.HostErrTailscaleIPInvalid()
		}
	} else {
		if h.Target == "" {
			d.fieldErr["target"] = m.HostErrTargetRequired()
		} else if err := (remote.Host{Name: "x", Target: h.Target}).Validate(); err != nil {
			d.fieldErr["target"] = m.HostErrTargetInvalid()
		}
	}
	if h.Name != "" {
		for _, existing := range a.windowOwner().hostMenu.hosts {
			if existing.ID != h.ID && existing.Name == h.Name {
				d.fieldErr["name"] = m.HostErrNameTaken()
				break
			}
		}
	}
	if !portOK {
		d.fieldErr["port"] = m.HostErrPort()
		d.advanced = true
	}
	if h.EffectiveTransport() != remote.TransportDirect && h.User != "" && strings.Contains(h.Target, "@") {
		d.fieldErr["user"] = m.HostErrUserConflict()
		d.advanced = true
	}
	for field, p := range map[string]string{"home": h.Home, "exe": h.Executable} {
		if p != "" && ((!filepath.IsAbs(p) && !strings.HasPrefix(p, "~/")) || strings.ContainsAny(p, "\x00\r\n")) {
			d.fieldErr[field] = m.HostErrPath()
			d.advanced = true
		}
	}
	return h, len(d.fieldErr) == 0
}

func (a *app) duplicateEndpointName(d *hostDialogState) string {
	h, _, portOK := a.buildHostFromDialog(d)
	if !portOK || h.Target == "" {
		return ""
	}
	for _, existing := range a.windowOwner().hostMenu.hosts {
		if existing.ID == h.ID {
			continue
		}
		if existing.Target == h.Target && existing.User == h.User && existing.Port == h.Port {
			return existing.Name
		}
	}
	return ""
}

func (a *app) isHostUpgrading(id string) bool {
	if id == "" || id == localHostID {
		return false
	}
	owner := a.windowOwner()
	if owner == nil || owner.views == nil {
		return false
	}
	v := owner.views.all[id]
	return v != nil && v.upgrading.Load()
}

func (a *app) editingLiveConnectionChanged(d *hostDialogState) bool {
	if d.editing.ID == "" || a.views == nil {
		return false
	}
	view := a.views.all[d.editing.ID]
	upgrading := view != nil && view.upgrading.Load()
	if view == nil || (!upgrading && !view.connecting && (view.host == nil || !view.host.snapshot().Connected)) {
		return false
	}
	h, _, portOK := a.buildHostFromDialog(d)
	if !portOK {
		return true
	}
	return !h.SameConnection(d.editing)
}

func (a *app) submitHostDialog(m locales.Messages, d *hostDialogState, reconnectLive bool) {
	d.submitted = true
	h, ok := a.validateHostDialog(m, d)
	if !ok {
		return
	}
	isEdit := h.ID != ""
	owner := a.windowOwner()
	if isEdit && owner.isHostUpgrading(h.ID) && (reconnectLive || a.editingLiveConnectionChanged(d)) {
		d.err = m.HostUpgradeLockNote()
		return
	}
	var expected *remote.Host
	if isEdit {
		cp := d.editing
		expected = &cp
	}
	gen := d.gen
	d.saving = true
	go func() {
		saved, err := remote.PutUnique(owner.home, h, expected)
		owner.update(func() {
			if owner.hostDlg.gen != gen {
				return
			}
			owner.hostDlg.saving = false
			if err != nil {
				owner.hostDlg.err = errtext.Text(err)
				return
			}
			owner.loadHostMenu()
			oldImg := owner.hostDlg.editing.IconImage
			draftImg := owner.hostDlg.iconImage
			if draftImg != saved.IconImage {
				owner.dropHostIconFile(draftImg, saved.IconImage)
			}
			if oldImg != "" && oldImg != saved.IconImage {
				owner.removeHostIconFile(oldImg)
			}
			owner.hostDlg.open = false
			if !isEdit {
				owner.selectRemoteHost(saved)
			} else if reconnectLive && !owner.isHostUpgrading(saved.ID) {
				owner.hosts.disconnect(saved.ID)
				owner.selectRemoteHost(saved)
			}
		})
	}()
}

func (a *app) confirmRemoveHost(m locales.Messages, h remote.Host) {
	owner := a.windowOwner()
	if owner.isHostUpgrading(h.ID) {
		return
	}
	a.confirm(m.HostRemoveTitle(h.Name), m.HostRemoveBody(), m.CommonRemove(), func() {
		// 确认弹开期间若已进入热升级，落盘前再次复查并拒绝移除，避免删掉正在升级的主机配置。
		if owner.isHostUpgrading(h.ID) {
			return
		}
		// 先在锁内核对并落盘移除，确认写盘成功后再切换视图与回收连接
		err := remote.RemoveIf(owner.home, h)
		owner.update(func() {
			owner.loadHostMenu()
			if err != nil {
				owner.displayed().err = errtext.Text(err)
				return
			}
			if h.IconImage != "" {
				owner.removeHostIconFile(h.IconImage)
			}
			if owner.views != nil && (owner.views.active.Load().viewID == h.ID || owner.views.target.viewID == h.ID) {
				if owner.hosts != nil {
					owner.hosts.disconnect(h.ID)
				}
				owner.selectLocalHost()
			} else if owner.hosts != nil {
				owner.hosts.disconnect(h.ID)
			}
			owner.setHostManuallyDisconnected(h.ID, false)
		})
	})
}

func filterAliases(aliases []remote.Alias, query string) []remote.Alias {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []remote.Alias
	for _, al := range aliases {
		if q != "" && !strings.HasPrefix(strings.ToLower(al.Name), q) && !strings.Contains(strings.ToLower(al.HostName), q) {
			continue
		}
		out = append(out, al)
		if len(out) >= 6 {
			break
		}
	}
	return out
}
