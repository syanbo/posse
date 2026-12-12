package app

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/store"
	"posse/locales"
)

// atCandidate 是在输入框里打 @ 时弹出的一项：群内可用 Agent、全局角色（发送即按需入群）、别人的 Agent 或群里的人。
type atCandidate struct {
	member *discMember // 群内 Agent；用不了的别人的 Agent 选中时提醒拥有者，名字留在正文里
	role   *store.Bot  // 尚未入群的全局角色：选中后放进接收者（句首）或留在正文自然编排（句中）
	person *discPerson
	can    bool // 能 @ 这个 Agent 让它执行：自己的，或拥有者放开给自己的
}

func (x atCandidate) name() string {
	if x.member != nil {
		return x.member.Name
	}
	if x.role != nil {
		return x.role.Name
	}
	return x.person.Name
}

// atToken 找光标前正在打的 @：返回 @ 的位置（按 rune）和后面打的字；没有返回 -1。
// @ 前面紧挨着英文字母、数字时（邮箱）不算；@ 和光标之间有空白就不算。
func atToken(text string, caret int) (int, string) {
	r := []rune(text)
	if caret > len(r) {
		caret = len(r)
	}
	for i := caret - 1; i >= 0; i-- {
		switch {
		case unicode.IsSpace(r[i]):
			return -1, ""
		case r[i] == '@' || r[i] == '＠': // 中文输入法打出的全角 @
			if i > 0 && r[i-1] < unicode.MaxASCII && (unicode.IsLetter(r[i-1]) || unicode.IsDigit(r[i-1])) {
				return -1, ""
			}
			return i, string(r[i+1 : caret])
		}
	}
	return -1, ""
}

// atCandidates 是按 query 筛出的候选（仅群内成员与人，保留给既有测试使用）。
func atCandidates(d *discDetail, members []discMember, query string) []atCandidate {
	return atCandidatesWithRoles(d, members, nil, query)
}

// atCandidatesWithRoles 按 query 同时检索「群内成员 + 尚未入群的全局角色 + 群内人员」。
func atCandidatesWithRoles(d *discDetail, members []discMember, roles []store.Bot, query string) []atCandidate {
	q := strings.ToLower(query)
	match := func(name string) bool { return q == "" || strings.Contains(strings.ToLower(name), q) }
	var mine, global, others, people []atCandidate
	inGroupRole := map[string]bool{}
	inGroupName := map[string]bool{}
	for i := range members {
		mem := &members[i]
		if mem.BotID != "" {
			inGroupRole[mem.BotID] = true
		}
		inGroupName[strings.ToLower(mem.Name)] = true
		if !match(mem.Name) {
			continue
		}
		if d.canUse(*mem) {
			mine = append(mine, atCandidate{member: mem, can: true})
		} else if p := d.person(mem.Owner); p != nil && p.State == "active" {
			others = append(others, atCandidate{member: mem})
		}
	}
	// 尚未入群的全局角色（支持按需 @ 入群）
	if d.writable() {
		for i := range roles {
			r := roles[i]
			if inGroupRole[r.ID] || inGroupName[strings.ToLower(r.Name)] {
				continue
			}
			if !match(r.Name) {
				continue
			}
			rc := r
			global = append(global, atCandidate{role: &rc, can: true})
		}
	}
	if d.collab != nil {
		for i := range d.collab.People {
			p := &d.collab.People[i]
			if p.State == "active" && p.FP != d.collab.Self && match(p.Name) {
				people = append(people, atCandidate{person: p})
			}
		}
	}
	return append(append(append(mine, global...), others...), people...)
}

// atState 是输入框里 @ 候选的状态。
type atState struct {
	hot     int  // 高亮的一项
	skip    int  // 按 Esc 关掉的那次 @ 的位置加一：接着打字不再弹，光标离开它（删掉、打了空格）后清掉
	caretTo int  // 下一帧把光标放到这里（选了候选、改了正文之后），-1 是不动
	focus   bool // 下一帧把焦点还给输入框（点了候选）
}

// pickAt 选中一项：
// - 群内可用 Agent 或句首全局角色追加到接收者列表；
// - 已有接单目标且在正文中间输入 @ 时，把 @名称 留在正文里以触发自然语言编排提示；
// - 人换成提醒接收者；用不了的别人的 Agent 补全名字留在正文里并提醒拥有者。
func (a *app) pickAt(text string, at int, query string, x atCandidate) string {
	b := &a.disc
	r := []rune(text)
	end := min(at+1+len([]rune(query)), len(r))
	inBody := len(b.targets) > 0 && strings.TrimSpace(string(r[:at])) != ""
	var insert string
	switch {
	case x.member != nil && x.can:
		if inBody {
			insert = "@" + x.member.Name + " "
		} else {
			b.addTarget(x.member.ID, discMaxTargets)
		}
	case x.role != nil:
		if inBody {
			insert = "@" + x.role.Name + " "
		} else {
			b.addTarget(x.role.ID, discMaxTargets)
		}
	case x.member != nil:
		b.setMention(x.member.Owner)
		insert = "@" + x.member.Name + " "
	default:
		b.setMention(x.person.FP)
	}
	out := string(r[:at]) + insert + string(r[end:])
	b.at = atState{caretTo: at + len([]rune(insert)), focus: true}
	return out
}

// atKeys 是候选开着时输入框的按键：上下选、回车或 Tab 选中、Esc 关掉；其余照常输入。
func (a *app) atKeys(k ui.TextKey, cands []atCandidate, at int, query string) bool {
	b := &a.disc
	if len(cands) == 0 || k.Mods&^ui.Shift != 0 {
		return false
	}
	switch k.Key {
	case ui.KeyUp:
		b.at.hot = (b.at.hot - 1 + len(cands)) % len(cands)
	case ui.KeyDown:
		b.at.hot = (b.at.hot + 1) % len(cands)
	case ui.KeyEnter, ui.KeyTab:
		if k.Mods != 0 {
			return false
		}
		k.SetText(a.pickAt(k.Text(), at, query, cands[min(b.at.hot, len(cands)-1)]))
	case ui.KeyEscape:
		b.at.skip = at + 1
	default:
		return false
	}
	return true
}

// atPopup 画候选：浮在输入区上面，左边对齐输入框。
func (a *app) atPopup(d *discDetail, box ui.Element, cands []atCandidate, at int, query string) {
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	hot := min(b.at.hot, len(cands)-1)
	// TODO(mygo 1.0): .Bottom(box.Bounds().H + 6) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Bottom(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	panel := ui.Column().Key("at-popup").Style(s.Position(s.Absolute), s.Left(12), s.Bottom(box.Bounds().H+6), s.Width(sz(300)), s.Padding(6), s.Gap(2))
	floating(panel).Children(func() {
		for i, x := range cands {
			row := ui.Row().Key(fmt.Sprint("at-", i)).Style(s.Gap(8), s.Padding(6, 8), s.Radius(rRow), s.Align(s.Center)).Role(ui.RoleButton)
			bg := s.Transparent
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if i == hot {
				bg = colors(t).tint
			} else if row.Hovered() {
				bg = colors(t).wash
			}
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
			row.Background(row.AnimateColor("bg", bg, hover))
			row.Children(func() {
				switch {
				case x.member != nil:
					a.memberRoleAvatar(x.member.BotID, x.member.Agent, smallIcon())
				case x.role != nil:
					a.roleAvatar(*x.role, smallIcon())
				default:
					ui.Box().Style(s.Width(smallIcon()), s.Height(smallIcon()), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
						ui.Icon(iconAt).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
					})
				}
				ui.Text(x.name()).Style(s.FontSize(fsBody), s.MaxLines(1), s.Shrink(1))
				ui.Spacer()
				if x.role != nil {
					ui.Text(m.GroupChatRoleBadge()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.MaxLines(1), s.NoShrink(true))
				} else if x.member != nil && !x.can {
					ui.Text(m.DiscAtOthersAgent(d.ownerName(x.member.Owner))).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.MaxLines(1), s.NoShrink(true))
				}
			})
			// TODO(mygo 1.0): this handler changes b.text, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			row.OnClick(func() {
				b.text = a.pickAt(b.text, at, query, x)
			})
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.writable() {
			hline().Style(s.Margin(2, 4))
			more := ui.Row().Key("at-open-role-modal").Style(s.Gap(8), s.Padding(6, 8), s.Radius(rRow), s.Align(s.Center)).Role(ui.RoleButton).Label(m.BotsModalBrowseOrNew())
			moreBg := s.Transparent
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if more.Hovered() {
				moreBg = colors(t).wash
			}
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			more.Background(more.AnimateColor("bg", moreBg, hover))
			more.Children(func() {
				ui.Box().Style(s.Width(smallIcon()), s.Height(smallIcon()), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
					ui.Icon(iconRole).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent))
				})
				ui.Text(m.BotsModalBrowseOrNew()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Accent), s.MaxLines(1), s.Shrink(1))
			})
			// TODO(mygo 1.0): this handler changes b.at, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			more.OnClick(func() {
				r := []rune(b.text)
				end := min(at+1+len([]rune(query)), len(r))
				b.text = string(r[:at]) + string(r[end:])
				b.at = atState{caretTo: at, skip: at + 1}
				a.openDiscRoleRecipientsModal(d, activeMembers(d), m)
			})
		}
	})
}

// canUse 报告本机这个人能不能 @ 这个 Agent、让它执行：自己的，和拥有者在访问设置里放开给自己的。
// 只决定界面里能不能选；房主和拥有者的电脑都会再核对。
func (d *discDetail) canUse(mem discMember) bool {
	if d.mine(mem.Owner) {
		return true
	}
	if d.collab == nil {
		return false
	}
	return mem.Access == "all" || slices.Contains(strings.Split(mem.Access, ","), d.collab.Self)
}

// accessSummary 是成员的访问设置写成一句话：只有拥有者时为空。
func accessSummary(m locales.Messages, d *discDetail, mem discMember) string {
	switch mem.Access {
	case "":
		return ""
	case "all":
		return m.DiscAccessEveryone()
	}
	var names []string
	for _, fp := range strings.Split(mem.Access, ",") {
		names = append(names, d.ownerName(fp))
	}
	return m.DiscAccessPeople(strings.Join(names, m.AppListSeparator()))
}

// memberAccessField 是成员表单里的「谁能 @ 它」：只有我、所有人、指定的人（勾选讨论里的人）。
func (a *app) memberAccessField(d *discDetail, f *memberForm) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Column().Style(s.Gap(6)).Children(func() {
		segmented(&f.access, m.DiscAccessLabel(), m.DiscAccessOnlyMe(), m.DiscAccessAll(), m.DiscAccessSome())
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if f.access == 2 {
			if f.people == nil {
				f.people = map[string]bool{}
			}
			some := false
			ui.Row().Style(s.Gap(12), s.Wrap(true)).Children(func() {
				for _, p := range d.collab.People {
					if p.FP == d.collab.Self || p.State != "active" {
						continue
					}
					some = true
					on := f.people[p.FP]
					// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep on in a *ui.Signal and pass it
					// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
					if ui.Checkbox(&on, p.Name).Key("access-" + p.FP).Changed() {
						f.people[p.FP] = on
					}
				}
			})
			if !some {
				ui.Text(m.DiscAccessNobody()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			}
		}
	})
}
