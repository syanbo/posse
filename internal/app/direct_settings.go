package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/daemon"
	"posse/internal/errtext"
	"posse/internal/rpc"
)

type directSettingsState struct {
	loaded      bool
	loading     bool
	lastLoad    time.Time
	info        daemon.DirectIdentityInfo
	peers       []daemon.DesktopPeer
	advertising bool
	advAnonID   string
	addFP       string
	addLabel    string
	copiedAt    time.Time
	busy        bool
	err         string
}

func (a *app) pollDirectSettings(force bool) {
	owner := a.windowOwner()
	ds := &owner.direct
	if ds.loading || owner.home == "" {
		return
	}
	if !force && ds.loaded && time.Since(ds.lastLoad) < 4*time.Second {
		return
	}
	ds.loading = true
	sock := daemon.SocketPath(owner.home)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var info daemon.DirectIdentityInfo
		ierr := rpc.Call(ctx, sock, "direct.identity", nil, &info)
		var peerResp struct {
			Peers []daemon.DesktopPeer `json:"peers"`
		}
		perr := rpc.Call(ctx, sock, "direct.peer.list", nil, &peerResp)
		owner.update(func() {
			s := &owner.direct
			s.loading = false
			s.loaded = true
			s.lastLoad = time.Now()
			if ierr == nil {
				s.info = info
				s.advertising = info.Advertising
			} else if s.err == "" {
				s.err = errtext.Text(ierr)
			}
			if perr == nil {
				s.peers = peerResp.Peers
			}
			owner.markDirty()
			owner.invalidateSettingsWindow()
		})
	}()
}

// mobileDirectMacCard 是独立设置窗口里的「Mac 间免 SSH 直连」被控端管理卡片（MF-2A-R1）：
// 展示完整本机 Ed25519 指纹（一键复制）与监听端口/地址，提供直连监听开关、按需 2 分钟 mDNS 局域网广播，
// 以及已授权桌面节点的查看、添加与即时吊销。
func (a *app) mobileDirectMacCard() {
	c := ui.Current()
	owner := a.windowOwner()
	owner.pollDirectSettings(false)
	ds := &owner.direct
	m := L()
	t := currentTheme(c)
	pal := colors(t)
	sock := daemon.SocketPath(owner.home)

	card().Style(style.Padding(20)).Children(func() {
		ui.Column().Style(style.Gap(12)).Children(func() {
			ui.Column().Style(style.Gap(4)).Children(func() {
				cardTitle(m.DirectCardTitle())
				ui.Text(m.DirectCardNote()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			})

			// 1. 监听状态与实际端口 / 地址
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				dotColor := pal.faint
				statusTxt := m.DirectCardNotListening()
				if ds.info.Listening && ds.info.Port > 0 {
					dotColor = pal.sage
					statusTxt = m.DirectCardListening(strconv.Itoa(ds.info.Port))
				}
				ui.Box().Style(style.Width(7), style.Height(7), style.Radius(full(7)), style.Background(dotColor))
				ui.Text(statusTxt).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Text), style.Grow(1))

				toggleLbl := m.DirectCardEnableListen()
				nextEnable := true
				if ds.info.ListenEnabled {
					toggleLbl = m.DirectCardDisableListen()
					nextEnable = false
				}
				pressable(textButton(toggleLbl).Disabled(ds.busy)).OnClick(func() {
					if ds.busy || sock == "" {
						return
					}
					ds.busy = true
					ds.err = ""
					owner.markDirty()
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						var info daemon.DirectIdentityInfo
						err := rpc.Call(ctx, sock, "direct.listen.set", map[string]any{"enabled": nextEnable}, &info)
						owner.update(func() {
							ds.busy = false
							if err != nil {
								ds.err = errtext.Text(err)
							} else {
								ds.info = info
							}
							owner.markDirty()
							owner.invalidateSettingsWindow()
						})
					}()
				})

				advLbl := m.DirectCardAdvertiseBtn()
				nextAdv := true
				if ds.advertising {
					advLbl = m.DirectCardStopAdvertise()
					nextAdv = false
				}
				pressable(textButton(advLbl).Disabled(ds.busy)).OnClick(func() {
					if ds.busy || sock == "" {
						return
					}
					ds.busy = true
					ds.err = ""
					owner.markDirty()
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						var res struct {
							Advertising bool   `json:"advertising"`
							AnonID      string `json:"anonId"`
						}
						err := rpc.Call(ctx, sock, "direct.mdns.advertise", map[string]any{"enabled": nextAdv, "ttlSec": 120}, &res)
						owner.update(func() {
							ds.busy = false
							if err != nil {
								ds.err = errtext.Text(err)
							} else {
								ds.advertising = res.Advertising
								ds.advAnonID = res.AnonID
								owner.pollDirectSettings(true)
							}
							owner.markDirty()
							owner.invalidateSettingsWindow()
						})
					}()
				})
			})

			// 展示可用直连地址（LAN & Tailscale）
			if ds.info.Port > 0 && (len(ds.info.Hosts) > 0 || ds.info.TSHost != "") {
				var eps []string
				if ds.info.TSHost != "" {
					eps = append(eps, fmt.Sprintf("%s:%d", ds.info.TSHost, ds.info.Port))
				}
				for _, h := range ds.info.Hosts {
					if h != ds.info.TSHost {
						eps = append(eps, fmt.Sprintf("%s:%d", h, ds.info.Port))
					}
				}
				if len(eps) > 0 {
					ui.Text(strings.Join(eps, "  ·  ")).Style(style.Font(monoFont), style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				}
			}

			// 2. 本机完整 64 位 Ed25519 公钥指纹 + 一键复制按钮
			if ds.info.Fingerprint != "" {
				hline()
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						mutedText(m.DirectCardFingerprint(), style.Grow(1))
						copyLbl := m.DirectCardCopyFP()
						if time.Since(ds.copiedAt) < 2*time.Second {
							copyLbl = m.DirectCardCopied()
						}
						pressable(textButton(copyLbl)).OnClick(func() {
							c.WriteClipboard(ds.info.Fingerprint)
							ds.copiedAt = time.Now()
							owner.markDirty()
							owner.invalidateSettingsWindow()
						})
					})
					ui.Text(ds.info.Fingerprint).Style(style.Font(monoFont), style.FontSize(fsSmall), style.TextColor(style.Palette.Text))
				})
			}

			hline()

			// 3. 已授权 Mac 列表 + 授权新 Mac 表单
			ui.Column().Style(style.Gap(8)).Children(func() {
				mutedText(m.DirectCardPeersHeading())
				if len(ds.peers) == 0 {
					ui.Text(m.DirectCardPeerEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				} else {
					for _, peer := range ds.peers {
						peer := peer
						ui.Row().Key("direct-peer-"+peer.Fingerprint).Style(style.Gap(8), style.Align(style.Center), style.Padding(8, 12), style.Radius(rRow), style.Background(pal.fill)).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								title := peer.Label
								if title == "" {
									title = peer.Fingerprint[:16]
								}
								bodyText(title, style.SingleLine(true), style.Ellipsis("…"))
								ui.Text(peer.Fingerprint).Style(style.Font(monoFont), style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
							})
							pressable(textButton(m.DirectCardPeerRevoke()).Style(style.TextColor(style.Palette.Danger)).Disabled(ds.busy)).OnClick(func() {
								if ds.busy || sock == "" {
									return
								}
								ds.busy = true
								ds.err = ""
								owner.markDirty()
								go func() {
									ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
									defer cancel()
									err := rpc.Call(ctx, sock, "direct.peer.rm", map[string]any{"fingerprint": peer.Fingerprint}, nil)
									owner.update(func() {
										ds.busy = false
										if err != nil {
											ds.err = errtext.Text(err)
										} else {
											owner.pollDirectSettings(true)
										}
										owner.markDirty()
										owner.invalidateSettingsWindow()
									})
								}()
							})
						})
					}
				}

				ui.Column().Style(style.Gap(6)).Children(func() {
					fieldInput(&ds.addFP, m.DirectCardPeerFPPlaceholder()).Element.Key("direct-peer-fp").Label(m.DirectCardPeerFPPlaceholder())
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
							fieldInput(&ds.addLabel, m.DirectCardPeerLabelPlaceholder()).Element.Key("direct-peer-label").Label(m.DirectCardPeerLabelPlaceholder())
						})
						pressable(accentButton(m.DirectCardPeerAddBtn()).Disabled(ds.busy)).OnClick(func() {
							fp := strings.ToLower(strings.TrimSpace(ds.addFP))
							lbl := strings.TrimSpace(ds.addLabel)
							if ds.busy || sock == "" || fp == "" {
								return
							}
							ds.busy = true
							ds.err = ""
							owner.markDirty()
							go func() {
								ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
								defer cancel()
								err := rpc.Call(ctx, sock, "direct.peer.add", map[string]any{"fingerprint": fp, "label": lbl}, nil)
								owner.update(func() {
									ds.busy = false
									if err != nil {
										ds.err = errtext.Text(err)
									} else {
										ds.addFP = ""
										ds.addLabel = ""
										owner.pollDirectSettings(true)
									}
									owner.markDirty()
									owner.invalidateSettingsWindow()
								})
							}()
						})
					})
				})
			})

			if ds.err != "" {
				smallText(ds.err, style.Palette.Danger)
			}
		})
	})
}
