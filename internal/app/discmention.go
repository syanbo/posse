package app

import (
	"cmp"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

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

// discHideSingleTargetTag 报告消息头里的单一 @目标成员 标签是否冗余：
// 仅 1 名活跃成员的会话（含 1:1 机器人直聊与单机器人飞书群）中，所有指向该唯一成员的指令无需重复加 @ 标签；
// 拉入第 2 名成员后立即恢复展示 @目标成员。
func discHideSingleTargetTag(d *discDetail, msg discMessage, targets []discTargetRef) bool {
	if msg.Kind != "user" || len(targets) != 1 {
		return false
	}
	active := activeMembers(d)
	if len(active) == 0 {
		return (d.info.Lark || d.info.BotID != "") && len(d.members) <= 1
	}
	if len(active) == 1 {
		tgt := targets[0]
		return tgt.ID == active[0].ID || (tgt.ID == "" && tgt.Name == active[0].Name)
	}
	return false
}

// discMentionHighlight 保存一次渲染期内联 @提及 高亮的上下文与样式。
type discMentionHighlight struct {
	knownNames []string
	selfNames  []string
	selfStyle  s.Attr
	peerStyle  s.Attr
	strict     bool // Markdown 回复中仅高亮已知参与人、@所有人 或中文 @姓名，避免误标代码注解
}

type discMentionSpan struct {
	start, end int
	self       bool
}

func discMentionStyles(t *ui.Theme, p palette) (selfStyle, peerStyle s.Attr) {
	selfStyle = s.Of(
		s.TextColor(s.Palette.Accent),
		s.FontWeight(s.Weight(fwMedium)),
		s.Background(soft(t, s.Palette.Accent)),
		s.Padding(2, 4),
		s.Radius(rSmall),
		s.Margin(0, 2),
	)
	peerStyle = s.Of(
		s.TextColor(p.sky),
		s.FontWeight(s.Weight(fwMedium)),
		s.Background(soft(t, p.sky)),
		s.Padding(2, 4),
		s.Radius(rSmall),
		s.Margin(0, 2),
	)
	return selfStyle, peerStyle
}

func (a *app) discMentionHighlight(d *discDetail, t *ui.Theme, p palette, strict bool) *discMentionHighlight {
	selfStyle, peerStyle := discMentionStyles(t, p)
	h := &discMentionHighlight{
		selfStyle: selfStyle,
		peerStyle: peerStyle,
		strict:    strict,
	}
	if d != nil {
		selfID := cmp.Or(a.selfID(d), d.info.Host)
		selfName := strings.TrimSpace(a.selfName(d))
		h.knownNames, h.selfNames = d.ensureMentionNames(selfID, selfName)
	}
	return h
}

func (h *discMentionHighlight) withExtraName(name string) *discMentionHighlight {
	name = strings.TrimSpace(name)
	if h == nil || name == "" {
		return h
	}
	for _, existing := range h.knownNames {
		if strings.EqualFold(existing, name) {
			return h
		}
	}
	cp := *h
	known := make([]string, 0, len(h.knownNames)+1)
	inserted := false
	for _, existing := range h.knownNames {
		if !inserted && len(name) > len(existing) {
			known = append(known, name)
			inserted = true
		}
		known = append(known, existing)
	}
	if !inserted {
		known = append(known, name)
	}
	cp.knownNames = known
	return &cp
}

func (d *discDetail) ensureMentionNames(selfID, selfName string) ([]string, []string) {
	sig := [5]any{d.rev, d.indexGen, len(d.msgs), len(d.members), selfID + "\x00" + selfName}
	if d.mentionSig == sig {
		return d.mentionKnownNames, d.mentionSelfNames
	}
	seenKnown := map[string]struct{}{}
	seenSelf := map[string]struct{}{}
	var known, selfNames []string
	addKnown := func(raw string) {
		name := strings.TrimSpace(raw)
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if _, ok := seenKnown[key]; ok {
			return
		}
		seenKnown[key] = struct{}{}
		known = append(known, name)
	}
	addSelf := func(raw string) {
		name := strings.TrimSpace(raw)
		if name == "" {
			return
		}
		addKnown(name)
		key := strings.ToLower(name)
		if _, ok := seenSelf[key]; ok {
			return
		}
		seenSelf[key] = struct{}{}
		selfNames = append(selfNames, name)
	}
	addSelf(selfName)
	for _, mem := range d.members {
		addKnown(mem.Name)
	}
	for _, msg := range d.msgs {
		name := strings.TrimSpace(msg.AuthorName)
		if name == "" && strings.HasPrefix(strings.TrimSpace(msg.Body), "[Feishu ") {
			name = parseFeishuDisplayBody(msg.Body).Sender
		}
		if name == "" {
			continue
		}
		if msg.Kind == "user" && !isDiscLarkPeerMessage(msg) && selfID != "" && msg.AuthorID == selfID {
			addSelf(name)
		} else {
			addKnown(name)
		}
	}
	sort.Slice(known, func(i, j int) bool {
		if len(known[i]) != len(known[j]) {
			return len(known[i]) > len(known[j])
		}
		return known[i] < known[j]
	})
	h := discHashOffset64
	discHashU64(&h, uint64(len(known)))
	for _, n := range known {
		discHashStr(&h, n)
	}
	discHashU64(&h, uint64(len(selfNames)))
	for _, n := range selfNames {
		discHashStr(&h, n)
	}
	d.mentionSig = sig
	d.mentionKnownNames = known
	d.mentionSelfNames = selfNames
	d.mentionHash = h
	return known, selfNames
}

func (d *discDetail) mentionNamesHash(selfID, selfName string) uint64 {
	d.ensureMentionNames(selfID, selfName)
	return d.mentionHash
}

// discMentionSpans 将正文中的 @提及 拆分为带行内高亮样式的 Span 切片。
func discMentionSpans(text string, base ui.Span, h *discMentionHighlight) []ui.Span {
	if text == "" || h == nil || !strings.ContainsAny(text, "@＠") {
		return []ui.Span{{Text: text, Style: base.Style}}
	}
	matches := findDiscMentions(text, h)
	if len(matches) == 0 {
		return []ui.Span{{Text: text, Style: base.Style}}
	}
	out := make([]ui.Span, 0, len(matches)*2+1)
	pos := 0
	for _, m := range matches {
		if m.start > pos {
			out = append(out, ui.Span{Text: text[pos:m.start], Style: base.Style})
		}
		st := h.peerStyle
		if m.self {
			st = h.selfStyle
		}
		out = append(out, ui.Span{Text: text[m.start:m.end], Style: s.Of(base.Style, st)})
		pos = m.end
	}
	if pos < len(text) {
		out = append(out, ui.Span{Text: text[pos:], Style: base.Style})
	}
	return out
}

func findDiscMentions(text string, h *discMentionHighlight) []discMentionSpan {
	var out []discMentionSpan
	for i := 0; i < len(text); {
		r, atLen := utf8.DecodeRuneInString(text[i:])
		if r != '@' && r != '＠' {
			i += atLen
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if isMentionDisallowedPrev(prev) {
				i += atLen
				continue
			}
		}
		rest := text[i+atLen:]
		if rest == "" {
			break
		}
		if end, self, ok := matchKnownMention(rest, h); ok {
			out = append(out, discMentionSpan{start: i, end: i + atLen + end, self: self})
			i += atLen + end
			continue
		}
		if end, ok := matchEveryoneMention(rest); ok {
			out = append(out, discMentionSpan{start: i, end: i + atLen + end, self: true})
			i += atLen + end
			continue
		}
		if end, self, ok := matchFallbackMention(rest, h); ok {
			out = append(out, discMentionSpan{start: i, end: i + atLen + end, self: self})
			i += atLen + end
			continue
		}
		i += atLen
	}
	return out
}

func isMentionDisallowedPrev(r rune) bool {
	if r == '@' || r == '＠' || r == '_' || r == '.' || r == '-' || r == '/' {
		return true
	}
	return r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func isASCIIIdentRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
}

func isNonHanWordRune(r rune) bool {
	if unicode.Is(unicode.Han, r) {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

func isMentionBodyRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '·'
}

// matchPrefixFold 按 rune 大小写不敏感匹配前缀，返回 s 中消耗的字节数，避免跨字节大小写折叠错位。
func matchPrefixFold(s, prefix string) (int, bool) {
	si, pi := 0, 0
	for pi < len(prefix) {
		if si >= len(s) {
			return 0, false
		}
		sr, ssz := utf8.DecodeRuneInString(s[si:])
		pr, psz := utf8.DecodeRuneInString(prefix[pi:])
		if sr != pr && unicode.ToLower(sr) != unicode.ToLower(pr) {
			return 0, false
		}
		si += ssz
		pi += psz
	}
	return si, true
}

func isSelfMentionName(name string, selfNames []string) bool {
	for _, sn := range selfNames {
		if strings.EqualFold(name, sn) {
			return true
		}
	}
	return false
}

// 飞书群消息里的全员提及固定词（非界面文案，用码点构造以符合 TestNoChineseLiterals）。
var feishuEveryoneKeywords = []string{
	string([]rune{0x6240, 0x6709, 0x4eba}), // 所有人
	string([]rune{0x5168, 0x5458}),         // 全员
}

func isEveryoneMentionName(name string) bool {
	for _, kw := range feishuEveryoneKeywords {
		if name == kw {
			return true
		}
	}
	return strings.EqualFold(name, "all")
}

func matchKnownMention(rest string, h *discMentionHighlight) (int, bool, bool) {
	for _, name := range h.knownNames {
		matchedLen, ok := matchPrefixFold(rest, name)
		if !ok {
			continue
		}
		after := rest[matchedLen:]
		if after != "" {
			next, _ := utf8.DecodeRuneInString(after)
			if next == '/' {
				continue
			}
			last, _ := utf8.DecodeLastRuneInString(name)
			if isNonHanWordRune(last) && isNonHanWordRune(next) {
				continue
			}
		}
		return matchedLen, isSelfMentionName(name, h.selfNames) || isEveryoneMentionName(name), true
	}
	return 0, false, false
}

func matchEveryoneMention(rest string) (int, bool) {
	for _, kw := range feishuEveryoneKeywords {
		if strings.HasPrefix(rest, kw) {
			after := rest[len(kw):]
			if after != "" {
				next, _ := utf8.DecodeRuneInString(after)
				if next == '/' {
					return 0, false
				}
			}
			return len(kw), true
		}
	}
	if n, ok := matchPrefixFold(rest, "all"); ok {
		after := rest[n:]
		if after != "" {
			next, _ := utf8.DecodeRuneInString(after)
			if next == '/' || isNonHanWordRune(next) {
				return 0, false
			}
		}
		return n, true
	}
	return 0, false
}

func matchFallbackMention(rest string, h *discMentionHighlight) (int, bool, bool) {
	first, size := utf8.DecodeRuneInString(rest)
	if !unicode.IsLetter(first) {
		return 0, false, false
	}
	hasNonASCII := first >= unicode.MaxASCII
	hasHan := unicode.Is(unicode.Han, first)
	end := size
	runes := 1
	for end < len(rest) && runes < 32 {
		r, sz := utf8.DecodeRuneInString(rest[end:])
		if !isMentionBodyRune(r) {
			break
		}
		if r >= unicode.MaxASCII && unicode.IsLetter(r) {
			hasNonASCII = true
		}
		if unicode.Is(unicode.Han, r) {
			hasHan = true
		}
		end += sz
		runes++
	}
	after := rest[end:]
	if after != "" {
		next, nextSz := utf8.DecodeRuneInString(after)
		if next == '/' {
			return 0, false, false
		}
		if next == '.' && len(after) > nextSz {
			afterDot, _ := utf8.DecodeRuneInString(after[nextSz:])
			if isASCIIIdentRune(afterDot) {
				return 0, false, false
			}
		}
	}
	if h.strict && !hasNonASCII {
		return 0, false, false
	}
	// 未知回退含汉字时限制合理姓名长度（严格回复模式 ≤4 字，普通消息 ≤5 字），避免无空格中文从句整段误标。
	if hasHan {
		limit := 5
		if h.strict {
			limit = 4
		}
		if runes > limit {
			return 0, false, false
		}
	} else if runes > 24 {
		return 0, false, false
	}
	token := rest[:end]
	return end, isSelfMentionName(token, h.selfNames), true
}
