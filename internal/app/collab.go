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
	c := ui.Current()
	cb := d.collab
	if cb == nil {
		return
	}
	t, m := c.Theme(), L()
	ui.Row().Style(style.Gap(4), style.MinWidth(0), style.Shrink(1)).Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.info.Mirror {
			color := style.Palette.TextMuted
			if cb.Connected {
				color = colors(t).sage
			}
			dot(color)
			label := m.CollabHostedBy(cb.HostName)
			ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(1), style.Shrink(1), style.MinWidth(0)).Tooltip(label)
			return
		}
		ui.Icon(iconShare).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.NoShrink(true))
		ui.Text(m.CollabSharedBadge()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
	})
}

// collabBanner 在输入区上面说清楚加入的讨论现在能不能发言：等批准、被移除、离线。返回输入区要不要隐藏。
func (a *app) collabBanner(d *discDetail) (hide bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	cb := d.collab
	if cb == nil {
		return false
	}
	banner := func(key string, ic *ui.SVG, color style.Color, title, body string, act func()) {
		elevSheet(ui.Row().Key(key)).Style(style.Gap(8), style.Padding(8, cardPad), style.Background(soft(t, color)), style.Align(style.Center)).Children(func() {
			ui.Icon(ic).Style(style.FontSize(fsBody), style.TextColor(color))
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(title).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.45))
				if body != "" {
					ui.Text(body).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45)).Selectable()
				}
			})
			if act != nil {
				act()
			}
		})
	}
	if !d.info.Mirror {
		if cb.Shared && !cb.Listening && cb.ListenError != "" {
			banner("collab-listen", iconHexAlert, style.Palette.Danger, m.CollabNotListening(), errtext.Text(fmt.Errorf("%s", cb.ListenError)), nil)
		}
		return false
	}
	switch cb.State {
	case "pending":
		body := m.CollabPendingBody(fpText(cb.HostID))
		if cb.Error != "" {
			body += "\n" + errtext.Text(fmt.Errorf("%s", cb.Error))
		}
		banner("collab-pending", iconHexOutline, colors(t).honey, m.CollabPendingTitle(cb.HostName), body, nil)
		return true
	case "rejected":
		banner("collab-rejected", iconHexAlert, style.Palette.Danger, m.CollabRejected(), errtext.Text(fmt.Errorf("%s", cb.Error)), nil)
		return true
	case "removed":
		banner("collab-removed", iconHexAlert, style.Palette.Danger, m.CollabRemovedNote(), "", nil)
		return true
	case "leaving":
		banner("collab-leaving", iconLeave, colors(t).honey, m.CollabLeavingNote(), "", nil)
		return true
	case "left":
		banner("collab-left", iconLeave, style.Palette.TextMuted, m.CollabLeftNote(), "", nil)
		return true
	}
	if d.guest() {
		if !cb.Connected {
			banner("collab-offline", iconHexAlert, colors(t).honey, m.CollabOfflineTitle(), "", nil)
		}
		banner("collab-guest", iconHexOutline, style.Palette.TextMuted, m.CollabGuestNote(), "", nil)
		return true
	}
	if !cb.Connected {
		body := m.CollabOfflineBody()
		if cb.Error != "" {
			body = errtext.Text(fmt.Errorf("%s", cb.Error)) + "\n" + body
		}
		banner("collab-offline", iconHexAlert, colors(t).honey, m.CollabOfflineTitle(), body, nil)
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if cb.Outbox > 0 || cb.Rejected > 0 {
		var parts []string
		if cb.Outbox > 0 {
			parts = append(parts, m.CollabOutboxPending(cb.Outbox))
		}
		if cb.Rejected > 0 {
			parts = append(parts, m.CollabOutboxRejected(cb.Rejected))
		}
		hline()
		ui.Text(strings.Join(parts, m.DiscColon())).Key("collab-outbox").Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, cardPad))
	}
	return false
}

// --- 右栏：参与的人、加入申请、分享

func (a *app) collabSection(d *discDetail) {
	c := ui.Current()
	t, m := c.Theme(), L()
	cb := d.collab
	archived := d.info.Status == "archived"
	if !d.hostRole() && cb == nil {
		return
	}
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(m.CollabPeople()).Style(style.Grow(1))
			if d.hostRole() && cb != nil && cb.Shared && !archived {
				// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
				iconButtonSized(iconLink, m.CollabInviteEllipsis(), compactBox(), smallIcon()).OnClick(func() {
					go a.discussionRequest().createInvite(d.key, false)
				})
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.hostRole() && (cb == nil || !cb.Shared) {
			if !archived {
				ui.Row().Children(func() {
					// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
					pressable(compactButton(m.CollabShareEllipsis())).OnClick(func() {
						a.askShare(m, d)
					})
				})
			}
			return
		}
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, r := range cb.Requests {
			// TODO(mygo 1.0): .Background(soft(t, colors(t).honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Key("req-"+r.ID).Style(style.Gap(6), style.Padding(8), style.Radius(rControl), style.Background(soft(t, colors(t).honey))).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(m.CollabNoticeRequest(r.Name)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.Shrink(1))
					if r.Role == "guest" {
						ui.Text(m.CollabGuestLabel()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					}
				})
				ui.Text(m.CollabPersonFP(fpText(r.FP))).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
				ui.Row().Style(style.Gap(8)).Children(func() {
					// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
					pressable(accentButton(m.CollabApprove())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.decide", map[string]any{"request": r.ID, "approve": true})
					})
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.CollabReject())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.decide", map[string]any{"request": r.ID, "approve": false})
					})
				})
			})
		}
		for _, p := range cb.People {
			a.personRow(d, p)
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.hostRole() && !archived {
			ui.Row().Children(func() {
				// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
				pressable(compactButton(m.CollabStopSharing())).OnClick(func() {
					q := a.discussionRequest()
					a.confirm(m.CollabStopSharing(), m.CollabStopSharingBody(), m.CollabStopSharing(), func() {
						q.discCall("discussion.share", map[string]any{"discussion": d.key, "on": false})
					})
				})
			})
		}
	})
}

func (a *app) personRow(d *discDetail, p discPerson) {
	c := ui.Current()
	t, m := c.Theme(), L()
	row := ui.Row().Key("person-"+p.FP).Style(style.Gap(8), style.Padding(6, 8), style.Radius(rRow), style.Align(style.Center))
	bg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if row.Hovered() {
		bg = colors(t).wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	row.Background(row.AnimateColor("bg", bg, hover))
	row.Children(func() {
		a.personAvatar(p.Avatar, p.FP, p.Name, tileMedium())
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Text(p.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1))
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
					ui.Text(strings.Join(tags, " · ")).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				}
			})
			status, color := m.CollabOffline(), style.Palette.TextMuted
			switch {
			case p.State == "left":
				status = m.CollabLeftLabel()
			case p.State == "removed":
				status = m.CollabRemovedLabel()
			case p.Online:
				status, color = m.CollabOnline(), colors(t).sage
			}
			ui.Text(status).Style(style.FontSize(fsSmall), style.TextColor(color))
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
		}
		if d.hostRole() && !p.Host {
			pm.Separator()
			if pm.Item(m.CollabRemovePersonEllipsis()).Icon(iconTrash).Danger().Chosen() {
				q := a.discussionRequest()
				a.confirm(m.CollabRemovePersonTitle(p.Name), m.CollabRemovePersonBody(), m.CommonRemove(), func() {
					q.discCall("discussion.person.remove", map[string]any{"discussion": d.key, "person": p.FP})
				})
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

func (a *app) inviteDialog() {
	c := ui.Current()
	t, m := c.Theme(), L()
	v := &a.disc.invite
	if !v.open {
		return
	}
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep v.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&v.open, func() {
		ui.Column().Style(style.Width(480), style.Gap(12)).Children(func() {
			titleText(m.CollabInviteTitle(), fsTitle)
			ui.Text(m.CollabInviteNote(v.expires.Local())).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if v.guest {
				ui.Text(m.CollabInviteGuestNote()).Style(style.FontSize(fsSmall), style.LineHeight(1.5))
			}
			// TODO(mygo 1.0): .Background(colors(t).fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(v.text).Key("invite-text").Style(style.FontSize(fsSmall), style.Font(monoFont), style.LineHeight(1.4), style.Padding(8, 10), style.Radius(rControl), style.Background(colors(t).fill), style.MaxLines(6)).Selectable()

			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text(m.CollabFingerprint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				ui.Text(fpText(v.fp)).Style(style.FontSize(fsBody), style.Font(monoFont)).Selectable()
				ui.Text(m.CollabAddresses()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				ui.Text(strings.Join(v.addrs, ", ")).Style(style.FontSize(fsSmall), style.Font(monoFont)).Selectable()
			})
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes v.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(textButton(m.CommonClose())).OnClick(func() {
					v.open = false
				})
				pressable(accentButton(m.CollabCopyInvite())).OnClick(func() {
					mygo.Clipboard.WriteText(v.text)
				})
			})
		})
	})
}

func (a *app) openJoin() {
	if owner := a.windowOwner(); owner != nil {
		if owner.views != nil && a != owner {
			if owner.host != nil {
				owner.host.prepareLocalReturn()
			}
			owner.views.show(owner.viewID)
		}
		a = owner
	}
	a.disc.join = joinForm{open: true}
	if text := mygo.Clipboard.ReadText(); strings.Contains(text, collaboration.InvitePrefix) {
		a.disc.join.text = text
	}
}

func (a *app) joinDialog() {
	c := ui.Current()
	t, m := c.Theme(), L()
	f := &a.disc.join
	if !f.open {
		return
	}
	if f.text != f.parsed {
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
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep f.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&f.open, func() {
		ui.Column().Style(style.Width(480), style.Gap(12)).Children(func() {
			titleText(m.CollabJoinTitle(), fsTitle)
			fieldArea(&f.text, m.CollabJoinPaste(), 72).AutoFocus()
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if f.err != "" {
				ui.Text(f.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if inv := f.inv; inv != nil {
				// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(style.Gap(6), style.Padding(12), style.Radius(rControl), style.Background(colors(t).wash)).Children(func() {
					ui.Text(m.CollabJoinFrom(inv.Title, inv.HostName)).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.45))
					ui.Text(m.CollabFingerprint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					ui.Text(fpText(inv.Host)).Style(style.FontSize(fsBody), style.Font(monoFont)).Selectable()
					ui.Text(m.CollabJoinCheck()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
				})
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(m.CollabAddresses()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					fieldInput(&f.addrs, "192.168.1.2:6791")
					ui.Text(m.CollabJoinAddrsNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
				})
			}
			ready := f.inv != nil && !f.busy
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes f.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					f.open = false
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(accentButton(m.CollabJoinSend()).Disabled(!ready)).Clicked() && ready {
					f.busy = true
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
								return
							}
							f.open = false
						})
						if err == nil {
							q.refresh()
							q.update(func() { q.app.openDiscussion(r.Discussion) })
						}
					}()
				}
			})
		})
	})
}
