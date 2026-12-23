package app

import (
	"fmt"
	"strings"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/store"
)

// atCandidate 是在输入框里打 @ 时弹出的一项：群内可用 Agent 或全局机器人。
type atCandidate struct {
	member *discMember
	role   *store.Bot
	can    bool
}

func (x atCandidate) name() string {
	if x.member != nil {
		return x.member.Name
	}
	if x.role != nil {
		return x.role.Name
	}
	return ""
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

// atCandidatesWithRoles 按 query 同时检索「群内成员 + 尚未入群的全局机器人」。
func atCandidatesWithRoles(d *discDetail, members []discMember, roles []store.Bot, query string) []atCandidate {
	q := strings.ToLower(query)
	match := func(name string) bool { return q == "" || strings.Contains(strings.ToLower(name), q) }
	var mine, global []atCandidate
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
		mine = append(mine, atCandidate{member: mem, can: true})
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
	return append(mine, global...)
}

// atState 是输入框里 @ 候选的状态。
type atState struct {
	hot      int  // 高亮的一项
	skip     int  // 按 Esc 关掉的那次 @ 的位置加一：接着打字不再弹，光标离开它（删掉、打了空格）后清掉
	caretTo  int  // 下一帧把光标放到这里（选了候选、改了正文之后），-1 是不动
	focus    bool // 下一帧把焦点还给输入框（点了候选）
	animated bool // 本次弹出已播过入场动画，上下键切换或继续过滤不再重播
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
	case x.member != nil:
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
		out := a.pickAt(k.Text(), at, query, cands[min(b.at.hot, len(cands)-1)])
		b.text = out
		k.SetText(out)
	case ui.KeyEscape:
		b.at.skip = at + 1
	default:
		return false
	}
	a.markDirty()
	return true
}

// atPopup 画候选：浮在输入区上面，左边对齐输入框。
func (a *app) atPopup(d *discDetail, box ui.Element, cands []atCandidate, at int, query string) {
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	hot := min(b.at.hot, len(cands)-1)
	panel := ui.Column().Key("at-popup").Style(s.Position(s.Absolute), s.Left(12), s.Bottom(box.Bounds().H+6), s.Width(sz(300)), s.Padding(6), s.Gap(2))
	floatingOnce(panel, &b.at.animated).Children(func() {
		for i, x := range cands {
			x := x
			row := ui.Row().Key(fmt.Sprint("at-", i)).Style(s.Gap(8), s.Padding(6, 8), s.Radius(rRow), s.Align(s.Center), hoverColorTransition).Role(ui.RoleButton)
			if i == hot {
				row.Style(s.Background(colors(t).tint))
			} else {
				row.Style(s.Background(s.Transparent), s.Hover(s.Background(colors(t).wash)))
			}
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
				}
			})
			row.OnClick(func() {
				b.text = a.pickAt(b.text, at, query, x)
				a.markDirty()
			})
		}
		if d.writable() {
			hline().Style(s.Margin(2, 4))
			more := ui.Row().Key("at-open-role-modal").Style(
				s.Gap(8), s.Padding(6, 8), s.Radius(rRow), s.Align(s.Center),
				s.Background(s.Transparent), s.Hover(s.Background(colors(t).wash)),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(m.BotsModalBrowseOrNew())
			more.Children(func() {
				ui.Box().Style(s.Width(smallIcon()), s.Height(smallIcon()), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
					ui.Icon(iconRole).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent))
				})
				ui.Text(m.BotsModalBrowseOrNew()).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Accent), s.MaxLines(1), s.Shrink(1))
			})
			more.OnClick(func() {
				r := []rune(b.text)
				end := min(at+1+len([]rune(query)), len(r))
				b.text = string(r[:at]) + string(r[end:])
				b.at = atState{caretTo: at, skip: at + 1}
				a.openDiscRoleRecipientsModal(d, activeMembers(d), m)
				a.markDirty()
			})
		}
	})
}

// canUse 局域网协作下线后，本机所有会话成员均由本机使用。
func (d *discDetail) canUse(mem discMember) bool {
	return true
}
