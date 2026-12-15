package app

// 讨论的局域网协作在窗口里的部分（docs/features/discussions.md「局域网多人」）：房主的分享、邀请、批准和成员，
// 加入者的加入、连接状态和退出。别人电脑上的 Agent 和执行只显示，不给操作。

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/collaboration"
	"posse/internal/errtext"
)

// 常驻进程暂停队列的原因（collab_join.go 的 collabLostReason、store.NeedsWorkspace）
const (
	collabLostReason = "connection to the host was lost; confirm to continue"
	needsWorkspace   = "choose a workspace on this computer"
	configConflict   = "the host's copy of this agent's settings differs from what you set on this computer; review and save its settings"
	needsConfirm     = "confirm this agent's settings on this computer before it runs requests"
)

type discCollab struct {
	Self, SelfName, HostID, HostName, State, Error, ListenError string
	Host, Shared, Listening, Connected                          bool
	People                                                      []discPerson
	Requests                                                    []discJoinRequest
	Accepts                                                     map[string]string
	Outbox, Rejected                                            int
}

type discPerson struct {
	FP, Name, State string
	Role            string // guest 是只读访客
	Avatar          string
	Host, Online    bool
	Generation      int64
}

type discJoinRequest struct {
	ID, FP, Name, Addr, State string
	Role                      string
	CreatedAt                 time.Time
}

type joinForm struct {
	open   bool
	text   string
	addrs  string
	inv    *collaboration.Invite
	err    string
	busy   bool
	parsed string // 上次解析的文本
}

type inviteView struct {
	open    bool
	text    string
	expires time.Time
	addrs   []string
	fp      string
	guest   bool // 只读访客的邀请
}

// mine：这个 Agent 或执行在不在这台电脑上（拥有者为空是房主自己的旧记录）。
func (d *discDetail) mine(owner string) bool {
	if d.collab == nil {
		return !d.info.Mirror || owner == ""
	}
	if owner == "" {
		return d.collab.Host
	}
	return owner == d.collab.Self
}

func (d *discDetail) person(fp string) *discPerson {
	if d.collab == nil {
		return nil
	}
	for i := range d.collab.People {
		if d.collab.People[i].FP == fp {
			return &d.collab.People[i]
		}
	}
	return nil
}

// ownerName 是 Agent 拥有者的名字（别人的才用得上）。
func (d *discDetail) ownerName(fp string) string {
	if p := d.person(fp); p != nil {
		return p.Name
	}
	if len(fp) > 8 {
		return fp[:8]
	}
	return fp
}

func (d *discDetail) online(fp string) bool {
	if p := d.person(fp); p != nil {
		return p.Online
	}
	return false
}

// writable：没归档；加入的讨论还要仍是成员，而且不是只读访客。
func (d *discDetail) writable() bool {
	if d.info.Status == "archived" {
		return false
	}
	return !d.info.Mirror || d.collab != nil && d.collab.State == "active" && !d.guest()
}

// guest：本机是以只读访客的身份加入这个讨论的。
func (d *discDetail) guest() bool {
	if !d.info.Mirror || d.collab == nil {
		return false
	}
	p := d.person(d.collab.Self)
	return p != nil && p.Role == "guest"
}

// hostRole：本机是这个讨论的房主（本机建的）。
func (d *discDetail) hostRole() bool { return !d.info.Mirror }

// fpText 把指纹的前 16 位分成四组，核对时好读。
func fpText(fp string) string {
	if len(fp) > 16 {
		fp = fp[:16]
	}
	var parts []string
	for i := 0; i < len(fp); i += 4 {
		parts = append(parts, fp[i:min(i+4, len(fp))])
	}
	return strings.Join(parts, " ")
}

// personName 是一个人现在的名字（改过名后按身份取最新的）；不在讨论的人员表里就用消息里存的 snapshot。
func (d *discDetail) personName(fp, snapshot string) string {
	if p := d.person(fp); p != nil && p.Name != "" {
		return p.Name
	}
	return snapshot
}

// --- 顶栏、横幅

// collabMeta 是顶栏元信息里协作的一项：房主写已分享，加入者写房主和连接状态。
func (a *app) collabMeta(d *discDetail) {
	cb := d.collab
	if cb == nil {
		return
	}
	_, p := curPalette()
	m := L()
	ui.Row().Style(style.Gap(4), style.MinWidth(0), style.Shrink(1)).Children(func() {
		if d.info.Mirror {
			color := style.Palette.TextMuted
			if cb.Connected {
				color = p.sage
			}
			dot(color)
			label := m.CollabHostedBy(cb.HostName)
			mutedText(label, style.MaxLines(1), style.Shrink(1), style.MinWidth(0)).Tooltip(label)
			return
		}
		styledIcon(iconShare, fsSmall, style.Palette.Accent)
		smallText(m.CollabSharedBadge(), style.Palette.Accent, style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
	})
}

// discCollabHidden 纯查询当前讨论是否因协作状态（待批准/被拒/被移出/离开中/只读访客）隐藏输入区，不产生界面元素。
func discCollabHidden(d *discDetail) bool {
	if d == nil || d.collab == nil || !d.info.Mirror {
		return false
	}
	switch d.collab.State {
	case "pending", "rejected", "removed", "leaving", "left":
		return true
	}
	return d.guest()
}

// collabBanner 在输入区上面说清楚加入的讨论现在能不能发言：等批准、被移除、离线。返回输入区要不要隐藏。
func (a *app) collabBanner(d *discDetail) (hide bool) {
	cb := d.collab
	if cb == nil {
		return false
	}
	t, p := curPalette()
	m := L()
	banner := func(key string, ic *ui.SVG, color style.Color, title, body string) {
		elevSheet(ui.Row().Key(key)).Style(style.Gap(8), style.Padding(8, cardPad), style.Background(soft(t, color)), style.Align(style.Center)).Children(func() {
			styledIcon(ic, fsBody, color)
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(title).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.45))
				if body != "" {
					mutedText(body, style.LineHeight(1.45)).Selectable()
				}
			})
		})
	}
	if !d.info.Mirror {
		if cb.Shared && !cb.Listening && cb.ListenError != "" {
			banner("collab-listen", iconHexAlert, style.Palette.Danger, m.CollabNotListening(), errtext.Text(fmt.Errorf("%s", cb.ListenError)))
		}
		return false
	}
	switch cb.State {
	case "pending":
		body := m.CollabPendingBody(fpText(cb.HostID))
		if cb.Error != "" {
			body += "\n" + errtext.Text(fmt.Errorf("%s", cb.Error))
		}
		banner("collab-pending", iconHexOutline, p.honey, m.CollabPendingTitle(cb.HostName), body)
		return true
	case "rejected":
		banner("collab-rejected", iconHexAlert, style.Palette.Danger, m.CollabRejected(), errtext.Text(fmt.Errorf("%s", cb.Error)))
		return true
	case "removed":
		banner("collab-removed", iconHexAlert, style.Palette.Danger, m.CollabRemovedNote(), "")
		return true
	case "leaving":
		banner("collab-leaving", iconLeave, p.honey, m.CollabLeavingNote(), "")
		return true
	case "left":
		banner("collab-left", iconLeave, style.Palette.TextMuted, m.CollabLeftNote(), "")
		return true
	}
	if d.guest() {
		if !cb.Connected {
			banner("collab-offline", iconHexAlert, p.honey, m.CollabOfflineTitle(), "")
		}
		banner("collab-guest", iconHexOutline, style.Palette.TextMuted, m.CollabGuestNote(), "")
		return true
	}
	if !cb.Connected {
		body := m.CollabOfflineBody()
		if cb.Error != "" {
			body = errtext.Text(fmt.Errorf("%s", cb.Error)) + "\n" + body
		}
		banner("collab-offline", iconHexAlert, p.honey, m.CollabOfflineTitle(), body)
	}
	if cb.Outbox > 0 || cb.Rejected > 0 {
		var parts []string
		if cb.Outbox > 0 {
			parts = append(parts, m.CollabOutboxPending(cb.Outbox))
		}
		if cb.Rejected > 0 {
			parts = append(parts, m.CollabOutboxRejected(cb.Rejected))
		}
		hline()
		mutedText(strings.Join(parts, m.DiscColon()), style.Padding(4, cardPad)).Key("collab-outbox")
	}
	return false
}

// --- 右栏：参与的人、加入申请、分享

func (a *app) collabSection(d *discDetail) {
	cb := d.collab
	archived := d.info.Status == "archived"
	if !d.hostRole() && cb == nil {
		return
	}
	t, p := curPalette()
	m := L()
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(m.CollabPeople()).Style(style.Grow(1))
			if d.hostRole() && cb != nil && cb.Shared && !archived {
				iconButtonSized(iconLink, m.CollabInviteEllipsis(), compactBox(), smallIcon()).OnClick(func() {
					go a.discussionRequest().createInvite(d.key, false)
				})
			}
		})
		if d.hostRole() && (cb == nil || !cb.Shared) {
			if !archived {
				ui.Row().Children(func() {
					pressable(compactButton(m.CollabShareEllipsis())).OnClick(func() { a.askShare(m, d); a.markDirty() })
				})
			}
			return
		}
		for _, r := range cb.Requests {
			ui.Column().Key("req-"+r.ID).Style(style.Gap(6), style.Padding(8), style.Radius(rControl), style.Background(soft(t, p.honey))).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(m.CollabNoticeRequest(r.Name)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.Shrink(1))
					if r.Role == "guest" {
						mutedText(m.CollabGuestLabel(), style.NoShrink(true))
					}
				})
				mutedText(m.CollabPersonFP(fpText(r.FP)), style.Font(monoFont))
				ui.Row().Style(style.Gap(8)).Children(func() {
					pressable(accentButton(m.CollabApprove())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.decide", map[string]any{"request": r.ID, "approve": true})
					})
					pressable(textButton(m.CollabReject())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.decide", map[string]any{"request": r.ID, "approve": false})
					})
				})
			})
		}
		for _, per := range cb.People {
			a.personRow(d, per)
		}
		if d.hostRole() && !archived {
			ui.Row().Children(func() {
				pressable(compactButton(m.CollabStopSharing())).OnClick(func() {
					q := a.discussionRequest()
					a.confirm(m.CollabStopSharing(), m.CollabStopSharingBody(), m.CollabStopSharing(), func() {
						q.discCall("discussion.share", map[string]any{"discussion": d.key, "on": false})
					})
					a.markDirty()
				})
			})
		}
	})
}

func (a *app) personRow(d *discDetail, p discPerson) {
	_, pal := curPalette()
	m := L()
	row := ui.Row().Key("person-"+p.FP).Style(style.Gap(8), style.Padding(6, 8), style.Radius(rRow), style.Align(style.Center), style.Background(style.Transparent), style.Hover(style.Background(pal.wash)), hoverColorTransition)
	row.Children(func() {
		a.personAvatar(p.Avatar, p.FP, p.Name, tileMedium())
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				bodyText(p.Name, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1))
				var tags []string
				if p.Host {
					tags = append(tags, m.CollabHostLabel())
				}
				if d.collab != nil && p.FP == d.collab.Self {
					tags = append(tags, m.CollabYouLabel())
				}
				if p.Role == "guest" {
					tags = append(tags, m.CollabGuestLabel())
				}
				if len(tags) > 0 {
					mutedText(strings.Join(tags, " · "), style.NoShrink(true))
				}
			})
			status, color := m.CollabOffline(), style.Palette.TextMuted
			switch {
			case p.State == "left":
				status = m.CollabLeftLabel()
			case p.State == "removed":
				status = m.CollabRemovedLabel()
			case p.Online:
				status, color = m.CollabOnline(), pal.sage
			}
			smallText(status, color)
		})
	})
	if d.collab != nil && p.FP == d.collab.Self {
		contextMenu(row, func(pm *popMenu) {
			if pm.Item(m.DiscEditProfile()).Icon(iconSettings).Chosen() {
				a.openSettingsRoute(settingsRouteProfile)
			}
		})
		return
	}
	if !d.writable() || p.State != "active" {
		return
	}
	contextMenu(row, func(pm *popMenu) {
		if pm.Item(m.CollabMentionPerson(p.Name)).Icon(iconAt).Chosen() {
			a.disc.setMention(p.FP)
			a.disc.answerQ = ""
			a.markDirty()
		}
		if d.hostRole() && !p.Host {
			pm.Separator()
			if pm.Item(m.CollabRemovePersonEllipsis()).Icon(iconTrash).Danger().Chosen() {
				q := a.discussionRequest()
				a.confirm(m.CollabRemovePersonTitle(p.Name), m.CollabRemovePersonBody(), m.CommonRemove(), func() {
					q.discCall("discussion.person.remove", map[string]any{"discussion": d.key, "person": p.FP})
				})
				a.markDirty()
			}
		}
	})
}

func (a *app) askShare(m interface {
	CollabShareTitle() string
	CollabShareBody() string
	CollabShareVerb() string
}, d *discDetail) {
	a = a.windowOwner()
	q := a.discussionRequest()
	key := d.key
	a.confirm(m.CollabShareTitle(), m.CollabShareBody(), m.CollabShareVerb(), func() {
		if q.call("discussion.share", map[string]any{"discussion": key, "on": true}, nil, 10*time.Second) == nil {
			q.createInvite(key, false)
		}
		q.refresh()
	})
	a.markDirty()
}

func (a *app) askLeave(m interface {
	CollabLeaveTitle() string
	CollabLeaveBody() string
	CollabLeave() string
}, d *discDetail) {
	a = a.windowOwner()
	q := a.discussionRequest()
	key := d.key
	a.confirm(m.CollabLeaveTitle(), m.CollabLeaveBody(), m.CollabLeave(), func() {
		if q.call("discussion.leave", map[string]any{"discussion": key}, nil, 30*time.Second) == nil {
			q.update(func() { a.closeDiscTabsForRoom(key) })
			q.refresh()
		}
	})
	a.markDirty()
}

// createInvite 生成一份邀请并打开邀请框（复制后由用户自己发出去）。
func (q discussionRequest) createInvite(key string, guest bool) {
	a := q.app
	var r struct {
		Invite      string
		Expires     time.Time
		Addrs       []string
		Fingerprint string
	}
	if q.call("discussion.invite", map[string]any{"discussion": key, "guest": guest}, &r, 10*time.Second) != nil {
		return
	}
	q.update(func() {
		a.disc.invite = inviteView{open: true, text: r.Invite, expires: r.Expires, addrs: r.Addrs, fp: r.Fingerprint, guest: guest}
	})
}

// collabDialog 将普通布尔状态与 ui.Dialog 的开关信号双向同步，供邀请框与加入框复用。
func (a *app) collabDialog(open *bool, body func(closeDialog func())) {
	openSig := ui.NewSignal(*open)
	ui.Watch(func() bool {
		a.sigs.track()
		return *open
	}, func(on, _ bool) {
		if openSig.Peek() != on {
			openSig.Set(on)
		}
	})
	ui.Dialog(openSig, func(_ ui.Element) {
		ui.Watch(openSig.Get, func(on, prev bool) {
			if prev && !on && *open {
				*open = false
				a.markDirty()
			}
		})
		body(func() {
			*open = false
			openSig.Set(false)
			a.markDirty()
		})
	})
}

func (a *app) inviteDialog() {
	v := &a.disc.invite
	a.collabDialog(&v.open, func(closeDialog func()) {
		a.reactive(func() {
			_, p := curPalette()
			m := L()
			ui.Column().Style(style.Width(480), style.Gap(12)).Children(func() {
				titleText(m.CollabInviteTitle(), fsTitle)
				mutedText(m.CollabInviteNote(v.expires.Local()), style.LineHeight(1.5))
				if v.guest {
					ui.Text(m.CollabInviteGuestNote()).Style(style.FontSize(fsSmall), style.LineHeight(1.5))
				}
				ui.Text(v.text).Key("invite-text").Style(style.FontSize(fsSmall), style.Font(monoFont), style.LineHeight(1.4), style.Padding(8, 12), style.Radius(rControl), style.Background(p.fill), style.MaxLines(6)).Selectable()

				ui.Column().Style(style.Gap(4)).Children(func() {
					mutedText(m.CollabFingerprint())
					bodyText(fpText(v.fp), style.Font(monoFont)).Selectable()
					mutedText(m.CollabAddresses())
					ui.Text(strings.Join(v.addrs, ", ")).Style(style.FontSize(fsSmall), style.Font(monoFont)).Selectable()
				})
				dialogFooter(m.CommonClose(), closeDialog, func() {
					pressable(accentButton(m.CollabCopyInvite())).OnClick(func() { mygo.Clipboard.WriteText(v.text) })
				})
			})
		})
	})
}

func (a *app) joinDialog() {
	f := &a.disc.join
	a.collabDialog(&f.open, func(closeDialog func()) {
		parseInvite := func() {
			if f.text == f.parsed {
				return
			}
			f.parsed, f.inv, f.err = f.text, nil, ""
			if strings.TrimSpace(f.text) != "" {
				if inv, err := collaboration.ParseInvite(f.text); err != nil {
					f.err = errtext.Text(err)
				} else {
					f.inv = &inv
					f.addrs = strings.Join(inv.Addrs, ", ")
				}
			}
		}
		parseInvite()
		textSig := ui.NewSignal(f.text)
		ui.Watch(textSig.Get, func(v, _ string) {
			if f.text != v {
				f.text = v
				parseInvite()
				a.markDirty()
			}
		})
		m := L()
		ui.Column().Style(style.Width(480), style.Gap(12)).Children(func() {
			titleText(m.CollabJoinTitle(), fsTitle)
			fieldAreaSig(textSig, m.CollabJoinPaste(), 72).Element.AutoFocus()
			a.reactive(func() {
				_, p := curPalette()
				m := L()
				parseInvite()
				if f.err != "" {
					smallText(f.err, style.Palette.Danger)
				}
				if inv := f.inv; inv != nil {
					ui.Column().Style(style.Gap(6), style.Padding(12), style.Radius(rControl), style.Background(p.wash)).Children(func() {
						bodyText(m.CollabJoinFrom(inv.Title, inv.HostName), style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.45))
						mutedText(m.CollabFingerprint())
						bodyText(fpText(inv.Host), style.Font(monoFont)).Selectable()
						mutedText(m.CollabJoinCheck(), style.LineHeight(1.45))
					})
					ui.Column().Style(style.Gap(6)).Children(func() {
						mutedText(m.CollabAddresses())
						fieldInput(&f.addrs, "192.168.1.2:6791")
						mutedText(m.CollabJoinAddrsNote(), style.LineHeight(1.45))
					})
				}
				ready := f.inv != nil && !f.busy
				dialogFooter(m.CommonCancel(), closeDialog, func() {
					pressable(accentButton(m.CollabJoinSend()).Disabled(!ready)).OnClick(func() {
						if f.inv == nil || f.busy {
							return
						}
						f.busy = true
						a.markDirty()
						var addrs []string
						for _, s := range strings.Split(f.addrs, ",") {
							if s = strings.TrimSpace(s); s != "" {
								addrs = append(addrs, s)
							}
						}
						text := f.text
						q := a.discussionRequest()
						go func() {
							var r struct{ Discussion string }
							err := q.call("discussion.join", map[string]any{"invite": text, "addrs": addrs}, &r, 30*time.Second)
							q.update(func() {
								f.busy = false
								if err != nil {
									f.err = errtext.Text(err)
									a.markDirty()
									return
								}
								f.open = false
								a.markDirty()
							})
							if err == nil {
								q.refresh()
								q.update(func() {
									q.app.openDiscussion(r.Discussion)
									q.app.markDirty()
								})
							}
						}()
					})
				})
			})
		})
	})
}
