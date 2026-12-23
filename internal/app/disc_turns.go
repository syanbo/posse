package app

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
)

// discBotMemCache 缓存某个全局机器人在右侧「记忆」Tab 中加载的 MEMORY.md 与 SOUL.md。
type discBotMemCache struct {
	loaded     bool
	loading    bool
	saving     bool
	memory     string
	soul       string
	quickDraft string
	err        string
	notice     string
	noticeAt   time.Time
}

// discTurnSummary 表示一轮机器人会话回合的紧凑摘要，用于顶部筛选、1px 回合分隔线与右侧回合目录。
type discTurnSummary struct {
	Index      int       // 1-based 回合序号
	Key        string    // 触发消息 ID（用于跳转定位与虚拟列表稳定键）
	PromptID   string    // 触发消息 ID
	Title      string    // 首行指令预览
	CreatedAt  time.Time // 回合开始时间
	FromLark   bool      // 是否来自飞书群同事消息
	Starred    bool      // 回合内是否包含关键消息
	Attention  bool      // 回合内是否待审批、待回答、同目录冲突、阻塞或失败待重试
	Active     bool      // 回合内是否正在执行
	StatusText string    // 分隔线右侧紧凑状态文案
	StatusKind string    // "done" | "active" | "wait" | "fail" | ""
	Duration   string    // 紧凑耗时
	MsgIDs     []string  // 归属本回合的消息 ID（便于精确过滤与跳转）
}

// discChatterGroup 表示连续未触发执行的飞书旁听群聊消息分组（默认收起成胶囊，展开后靠右展示）。
type discChatterGroup struct {
	ID   string
	Msgs []discMessage
}

// feishuDisplayQuote 表示从飞书入站信封里解析出的结构化引用摘要（仅用于 UI 展示与点击跳转，不改动库内原文）。
type feishuDisplayQuote struct {
	MsgID  string
	Author string
	Title  string
	Text   string
}

// feishuDisplayMsg 表示剥离飞书机器元信息（[Feishu ...] / [Recent group messages ...] / [Quoted message ...] / <card>）后的可读展示结构。
type feishuDisplayMsg struct {
	FromFeishu bool
	Quote      *feishuDisplayQuote
	Body       string
}

// parseFeishuDisplayBody 将飞书入站给 Agent 的上下文信封解析为干净的人类可读正文与结构化引用预览，
// 避免原始 [Feishu chat_id=...] 或引用卡片闭合标签 </card> 直接裸露在聊天气泡中。
func parseFeishuDisplayBody(raw string) feishuDisplayMsg {
	s := strings.TrimSpace(raw)
	if s == "" {
		return feishuDisplayMsg{}
	}
	res := feishuDisplayMsg{Body: s}
	// 1. 剥离首部 [Feishu ...] 元信息头
	for strings.HasPrefix(s, "[Feishu ") {
		nl := strings.IndexByte(s, '\n')
		if nl < 0 {
			res.FromFeishu = true
			s = ""
			break
		}
		if strings.HasSuffix(strings.TrimSpace(s[:nl]), "]") {
			res.FromFeishu = true
			s = strings.TrimLeft(s[nl+1:], "\r\n")
		} else {
			break
		}
	}
	// 2. 循环剥离紧随其后的 [Auto-triage]、[Recent group messages (...)] 与 [Quoted message ...] 上下文块
	for {
		s = strings.TrimLeft(s, "\r\n")
		if strings.HasPrefix(s, "[Auto-triage]") {
			if idx := strings.Index(s, "\n\n"); idx >= 0 {
				s = strings.TrimLeft(s[idx+2:], "\r\n")
				continue
			}
			break
		}
		if strings.HasPrefix(s, "[Recent group messages") {
			if next, ok := stripFeishuRecentGroupBlock(s); ok {
				s = next
				continue
			}
			break
		}
		if strings.HasPrefix(s, "[Quoted message ") {
			nl := strings.IndexByte(s, '\n')
			if nl < 0 {
				break
			}
			head := strings.TrimSpace(s[:nl])
			rest := strings.TrimLeft(s[nl+1:], "\r\n")
			q := &feishuDisplayQuote{}
			// 格式：[Quoted message om_xxx · 作者 · 时间]
			inner := strings.TrimSuffix(strings.TrimPrefix(head, "[Quoted message "), "]")
			parts := strings.Split(inner, "·")
			if len(parts) >= 1 {
				if id := strings.TrimSpace(parts[0]); strings.HasPrefix(id, "om_") {
					q.MsgID = id
				}
			}
			if len(parts) >= 2 {
				q.Author = strings.TrimSpace(parts[1])
			}
			// 2a. 引用块为 <card ...>...</card>：提取卡片 title/subtitle 并完整吞掉至 </card>
			if strings.HasPrefix(rest, "<card") {
				if endTag := strings.Index(rest, "</card>"); endTag >= 0 {
					cardChunk := rest[:endTag]
					q.Title = extractXMLAttr(cardChunk, "title")
					q.Text = extractXMLAttr(cardChunk, "subtitle")
					if q.Text == "" {
						if gt := strings.IndexByte(cardChunk, '>'); gt >= 0 {
							q.Text = firstCleanLine(cardChunk[gt+1:])
						}
					}
					rest = strings.TrimLeft(rest[endTag+len("</card>"):], "\r\n")
					res.Quote = q
					s = rest
					continue
				}
			}
			// 2b. 引用块为合并转发 <forwarded_messages>...</forwarded_messages>：完整吞掉并提取首条可读摘要
			if strings.HasPrefix(rest, "<forwarded_messages") {
				if endTag := strings.Index(rest, "</forwarded_messages>"); endTag >= 0 {
					chunk := rest[:endTag]
					if gt := strings.IndexByte(chunk, '>'); gt >= 0 {
						q.Text = firstForwardedSummary(chunk[gt+1:])
					}
					rest = strings.TrimLeft(rest[endTag+len("</forwarded_messages>"):], "\r\n")
					res.Quote = q
					s = rest
					continue
				}
			}
			// 2c. 长引用被截断时（以 …\n\n 结尾）优先按截断点分离，否则按双换行分离
			if ell := strings.Index(rest, "…\n\n"); ell >= 0 {
				q.Text = firstCleanLine(rest[:ell])
				res.Quote = q
				s = strings.TrimLeft(rest[ell+len("…\n\n"):], "\r\n")
				continue
			}
			if idx := strings.Index(rest, "\n\n"); idx >= 0 {
				q.Text = firstCleanLine(rest[:idx])
				res.Quote = q
				s = strings.TrimLeft(rest[idx+2:], "\r\n")
				continue
			}
			// 若后面没有双换行，保留原文避免误删用户消息
			break
		}
		break
	}
	// 3. 清理行内飞书附件/富文本标签，转为友好展示文本
	s = cleanFeishuInlineTags(strings.TrimSpace(s))
	if s == "" && !res.FromFeishu {
		res.Body = strings.TrimSpace(raw)
		return res
	}
	res.Body = s
	return res
}

// stripFeishuRecentGroupBlock 精准跳过飞书网关注入的 [Recent group messages (N)] 整块上下文：
// 群聊条目内常包含多段空行（\n\n）与 <card>...</card>，不能在第一个空行截断，而应定位到
// 紧随其后的 [Quoted message ] 或最后一条「\n- [YYYY-MM-DD HH:MM] 」条目结束处。
func stripFeishuRecentGroupBlock(s string) (string, bool) {
	if qi := strings.Index(s, "\n\n[Quoted message "); qi >= 0 {
		return strings.TrimLeft(s[qi+2:], "\r\n"), true
	}
	lastItemEnd := lastFeishuRecentItemPos(s)
	if lastItemEnd < 0 {
		if idx := strings.Index(s, "\n\n"); idx >= 0 {
			return strings.TrimLeft(s[idx+2:], "\r\n"), true
		}
		return "", false
	}
	tail := s[lastItemEnd:]
	if strings.Contains(tail, "<card") {
		if endCard := strings.Index(tail, "</card>"); endCard >= 0 {
			after := tail[endCard+len("</card>"):]
			if nn := strings.Index(after, "\n\n"); nn >= 0 {
				return strings.TrimLeft(after[nn+2:], "\r\n"), true
			}
			return strings.TrimLeft(after, "\r\n"), true
		}
	}
	if ell := strings.Index(tail, "…\n\n"); ell >= 0 {
		return strings.TrimLeft(tail[ell+len("…\n\n"):], "\r\n"), true
	}
	if nn := strings.Index(tail, "\n\n"); nn >= 0 {
		return strings.TrimLeft(tail[nn+2:], "\r\n"), true
	}
	return "", false
}

// lastFeishuRecentItemPos 返回字符串中最后一个 "\n- [YYYY-MM-DD HH:MM] " 之后的索引位置，未命中返回 -1。
func lastFeishuRecentItemPos(s string) int {
	const prefix = "\n- ["
	const minItemLen = len("\n- [2006-01-02 15:04] ")
	last := -1
	for off := 0; off < len(s); {
		idx := strings.Index(s[off:], prefix)
		if idx < 0 {
			break
		}
		pos := off + idx
		if pos+minItemLen <= len(s) {
			b := s[pos : pos+minItemLen]
			if b[8] == '-' && b[11] == '-' && b[14] == ' ' && b[17] == ':' && b[20] == ']' && b[21] == ' ' &&
				isASCII4Digits(b[4:8]) && isASCII2Digits(b[9:11]) && isASCII2Digits(b[12:14]) &&
				isASCII2Digits(b[15:17]) && isASCII2Digits(b[18:20]) {
				last = pos + minItemLen
			}
		}
		off = pos + len(prefix)
	}
	return last
}

func isASCII2Digits(s string) bool {
	return len(s) == 2 && s[0] >= '0' && s[0] <= '9' && s[1] >= '0' && s[1] <= '9'
}

func isASCII4Digits(s string) bool {
	return len(s) == 4 && isASCII2Digits(s[:2]) && isASCII2Digits(s[2:])
}

func firstForwardedSummary(s string) string {
	for s != "" {
		line, rest, _ := strings.Cut(s, "\n")
		s = rest
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "[20") || strings.HasPrefix(line, "<") {
			continue
		}
		return line
	}
	return ""
}

func extractXMLAttr(tag, attr string) string {
	gt := strings.IndexByte(tag, '>')
	head := tag
	if gt >= 0 {
		head = tag[:gt]
	}
	needle := attr + `="`
	idx := strings.Index(head, needle)
	if idx < 0 {
		return ""
	}
	val := head[idx+len(needle):]
	end := strings.IndexByte(val, '"')
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(val[:end])
}

func firstCleanLine(s string) string {
	for s != "" {
		line, rest, _ := strings.Cut(s, "\n")
		s = rest
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>-*` "))
		if line != "" && line != "---" {
			return line
		}
	}
	return ""
}

func cleanFeishuInlineTags(s string) string {
	if strings.Contains(s, "<p>") || strings.Contains(s, "</p>") {
		s = strings.ReplaceAll(s, "</p><p>", "\n")
		s = strings.ReplaceAll(s, "<p>", "")
		s = strings.ReplaceAll(s, "</p>", "")
	}
	if !strings.Contains(s, "<file ") && !strings.Contains(s, "<image ") {
		return strings.TrimSpace(s)
	}
	var out strings.Builder
	for s != "" {
		fi := strings.Index(s, "<file ")
		ii := strings.Index(s, "<image ")
		pos := -1
		isFile := false
		if fi >= 0 && (ii < 0 || fi < ii) {
			pos, isFile = fi, true
		} else if ii >= 0 {
			pos, isFile = ii, false
		}
		if pos < 0 {
			out.WriteString(s)
			break
		}
		out.WriteString(s[:pos])
		end := strings.Index(s[pos:], "/>")
		if end < 0 {
			out.WriteString(s[pos:])
			break
		}
		tag := s[pos : pos+end+2]
		if isFile {
			name := extractXMLAttr(tag, "name")
			if name != "" {
				out.WriteString("📎 " + name)
			} else {
				out.WriteString("📎 file")
			}
		} else {
			out.WriteString("🖼 image")
		}
		s = s[pos+end+2:]
	}
	return strings.TrimSpace(out.String())
}

// isDiscLarkPeerMessage 判断该消息是否为飞书群同步进来的同事发言（区别于本机主人自己）。
func isDiscLarkPeerMessage(msg discMessage) bool {
	return strings.HasPrefix(msg.AuthorID, "lark:")
}

// isDiscAgentSide 判断该消息是否归属左侧「Agent / 系统卡片」泳道；其余人类消息归右侧泳道。
func isDiscAgentSide(msg discMessage) bool {
	if msg.Card != nil {
		return true
	}
	switch msg.Kind {
	case "reply", "question", "delegate":
		return true
	}
	return false
}

// isDiscChatterCandidate 判断消息是否为未触发执行的飞书群旁听同事消息（可折叠归组）。
func isDiscChatterCandidate(d *discDetail, msg discMessage) bool {
	if msg.Kind != "user" || msg.Card != nil || msg.KeyAt != nil || !isDiscLarkPeerMessage(msg) {
		return false
	}
	if len(msg.targetList()) > 0 {
		return false
	}
	return len(d.execsFor(msg.ID, nil)) == 0
}

// execNeedsLeftRow 判断关联到某条用户指令的执行是否应独立投影为左侧全宽 Agent 执行行：
// 未定稿（进行中/待审批/冲突/阻塞/排队）或失败/可重试的轮次全归左侧，不再挤压在用户右侧气泡下方；
// 已落到后续可见回复上的已完成轮次由回复底部的 discReplyFooter 承接，避免上下双尾巴。
func execNeedsLeftRow(d *discDetail, x discExec) bool {
	if x.State == "done" && d.hasVisibleReply(x.ID) {
		return false
	}
	if x.State == "merged" {
		return false
	}
	return true
}

// buildDiscFeedItems 将扁平的 d.msgs + d.execs 投影为无框极简分隔线回合流（保持虚拟列表按原子行测高与精确跳转）：
// 1. 同一触发指令及其执行、审批、中间提问与回复聚为一个回合（turn_div + human_msg + exec_left + agent_msg）；
// 2. 连续 2 条及以上未触发执行的飞书群旁听消息自动折成 chatter_group 胶囊；
// 3. 按当前筛选（""全部 / "attention"待处理 / "starred"关键）过滤并输出右侧回合目录。
func formatExecDurationPure(x discExec) string {
	if x.StartedAt == nil {
		return ""
	}
	var dur time.Duration
	if x.EndedAt != nil {
		dur = x.EndedAt.Sub(*x.StartedAt)
	} else if x.State == "starting" || x.State == "running" || x.State == "waiting" {
		dur = time.Since(*x.StartedAt)
	} else {
		return ""
	}
	if dur < 0 {
		dur = 0
	}
	sec := int(dur.Seconds())
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm %02ds", sec/60, sec%60)
	default:
		return fmt.Sprintf("%dh %02dm", sec/3600, (sec%3600)/60)
	}
}

func buildDiscFeedItems(d *discDetail, filter string, expandedChatter map[string]bool) ([]discListItem, []discTurnSummary) {
	if d == nil {
		return nil, nil
	}
	m := appL()
	type rawEntry struct {
		turnIdx int // -1 表示旁听/独立外部卡片
		items   []discListItem
	}

	var entries []rawEntry
	var turns []discTurnSummary
	execToTurn := map[string]int{}
	qToTurn := map[string]int{}
	turnByMsg := map[string]int{}

	// 预先为每个带待审批权限的执行建立索引，确保待审批回合稳定标为 attention。
	execHasPerm := map[string]bool{}
	for _, perm := range d.perms {
		if perm.ExecID != "" {
			execHasPerm[perm.ExecID] = true
		}
	}

	var chatterBuf []discMessage
	flushChatter := func() {
		if len(chatterBuf) == 0 {
			return
		}
		if len(chatterBuf) == 1 {
			entries = append(entries, rawEntry{
				turnIdx: -1,
				items:   []discListItem{{kind: "msg", msg: chatterBuf[0]}},
			})
		} else {
			grp := discChatterGroup{
				ID:   "chatter-" + chatterBuf[0].ID,
				Msgs: append([]discMessage(nil), chatterBuf...),
			}
			it := discListItem{kind: "chatter_group", chatter: grp}
			entryItems := []discListItem{it}
			if expandedChatter[grp.ID] {
				for _, cm := range grp.Msgs {
					entryItems = append(entryItems, discListItem{kind: "msg", msg: cm})
				}
			}
			entries = append(entries, rawEntry{turnIdx: -1, items: entryItems})
		}
		chatterBuf = nil
	}

	appendToTurn := func(tidx int, it discListItem) {
		entries = append(entries, rawEntry{turnIdx: tidx, items: []discListItem{it}})
	}

	for _, msg := range d.msgs {
		if isDiscChatterCandidate(d, msg) {
			chatterBuf = append(chatterBuf, msg)
			continue
		}
		flushChatter()

		// 1. 第三方飞书只读卡片（无执行归属）：独立靠左宽幅展示，不强行算作人工指令回合
		if msg.Card != nil && msg.Kind == "user" && len(d.execsFor(msg.ID, msg.targetList())) == 0 {
			entries = append(entries, rawEntry{
				turnIdx: -1,
				items:   []discListItem{{kind: "msg", msg: msg}},
			})
			continue
		}

		// 2. 回复、提问、回答优先归属其对应的父回合
		if msg.Kind == "reply" || msg.Kind == "question" || msg.Kind == "delegate" {
			tidx, ok := execToTurn[msg.Execution]
			if !ok && msg.Quote != "" {
				tidx, ok = turnByMsg[msg.Quote]
			}
			if ok {
				t := &turns[tidx]
				t.MsgIDs = append(t.MsgIDs, msg.ID)
				if msg.KeyAt != nil {
					t.Starred = true
				}
				if msg.Kind == "question" {
					qToTurn[msg.Question] = tidx
					if !answered(d, msg) && d.execs[msg.Execution].State == "waiting" {
						t.Attention = true
						t.StatusKind = "wait"
						t.StatusText = m.DiscExecWaiting()
					}
				}
				if msg.Kind == "reply" && msg.Outcome == "failed" {
					t.Attention = true
					t.StatusKind = "fail"
					t.StatusText = m.CommonFailed()
				}
				appendToTurn(tidx, discListItem{kind: "msg", msg: msg})
				continue
			}
			// 孤立的历史回复/提问（翻页截断了父消息）：直接展示不丢消息
			entries = append(entries, rawEntry{turnIdx: -1, items: []discListItem{{kind: "msg", msg: msg}}})
			continue
		}

		if msg.Kind == "answer" {
			if tidx, ok := qToTurn[msg.Question]; ok {
				t := &turns[tidx]
				t.MsgIDs = append(t.MsgIDs, msg.ID)
				if msg.KeyAt != nil {
					t.Starred = true
				}
				appendToTurn(tidx, discListItem{kind: "msg", msg: msg})
				continue
			}
		}

		// 3. 人类指令（触发执行或普通发言）：起新回合（极简 1px 分隔线）
		xs := d.execsFor(msg.ID, msg.targetList())
		tidx := len(turns)
		summary := discTurnSummary{
			Index:     tidx + 1,
			Key:       msg.ID,
			PromptID:  msg.ID,
			Title:     cmp.Or(firstLineText(msg.Body), m.DiscNoMessagesHint()),
			CreatedAt: msg.CreatedAt,
			FromLark:  isDiscLarkPeerMessage(msg),
			Starred:   msg.KeyAt != nil,
			MsgIDs:    []string{msg.ID},
		}
		var leftExecs []discExec
		for _, x := range xs {
			execToTurn[x.ID] = tidx
			if execNeedsLeftRow(d, x) {
				leftExecs = append(leftExecs, x)
			}
			if dur := formatExecDurationPure(x); dur != "" && summary.Duration == "" {
				summary.Duration = dur
			}
			switch x.State {
			case "running", "starting":
				summary.Active = true
				if execHasPerm[x.ID] {
					summary.Attention = true
					summary.StatusKind = "wait"
					summary.StatusText = m.DiscPermRequired()
				} else if summary.StatusKind != "wait" {
					summary.StatusKind = "active"
					summary.StatusText = m.CommonInProgress()
				}
			case "waiting", "held", "blocked":
				summary.Attention = true
				summary.StatusKind = "wait"
				summary.StatusText, _ = execStatus(m, x)
			case "failed", "interrupted", "revoked":
				summary.Attention = true
				summary.StatusKind = "fail"
				summary.StatusText, _ = execStatus(m, x)
			case "stopped", "cancelled":
				mem := d.member(x.Member)
				if d.mine(x.Owner) && d.writable() && mem != nil && mem.RemovedAt == nil && !retried(d, x) {
					summary.Attention = true
					summary.StatusKind = "fail"
				}
				if summary.StatusText == "" {
					summary.StatusText, _ = execStatus(m, x)
				}
			case "queued":
				if summary.StatusKind == "" {
					summary.StatusKind = "wait"
					summary.StatusText = m.DiscExecQueued()
				}
			case "done":
				if summary.StatusKind == "" {
					summary.StatusKind = "done"
					summary.StatusText = m.CommonDone()
				}
			}
		}
		turns = append(turns, summary)
		turnByMsg[msg.ID] = tidx

		// 回合分隔线挂在触发消息自身顶部（turnIdx >= 0），避免 20px 细行与 100px 消息行交替导致虚拟列表高度估算抖动
		turnItems := make([]discListItem, 0, 1+len(leftExecs))
		turnItems = append(turnItems, discListItem{kind: "msg", msg: msg, turnIdx: tidx, hasTurnHeader: true})
		if len(leftExecs) > 0 {
			turnItems = append(turnItems, discListItem{
				kind:  "exec_left",
				msg:   msg,
				execs: leftExecs,
			})
		}
		entries = append(entries, rawEntry{turnIdx: tidx, items: turnItems})
	}
	flushChatter()

	// 组装最终虚拟列表项并按筛选条件过滤
	out := make([]discListItem, 0, len(entries)*2+2)
	if d.more {
		out = append(out, discListItem{kind: "older"})
	}
	for _, e := range entries {
		if filter != "" {
			if e.turnIdx < 0 {
				// 筛选待处理/关键回合时，隐藏非回合旁听杂项；但若单条消息本身是关键消息则保留
				if filter == "starred" && len(e.items) == 1 && e.items[0].kind == "msg" && e.items[0].msg.KeyAt != nil {
					out = append(out, e.items...)
				}
				continue
			}
			t := turns[e.turnIdx]
			if filter == "attention" && !t.Attention {
				continue
			}
			if filter == "starred" && !t.Starred {
				continue
			}
		}
		for _, it := range e.items {
			if it.hasTurnHeader {
				t := turns[it.turnIdx]
				it.turnHeader = &t
			}
			out = append(out, it)
		}
	}
	if d.moreAfter {
		out = append(out, discListItem{kind: "newer"})
	}
	return out, turns
}

// discTurnFilterBar 在消息流顶部渲染极简筛选条（全部 / 待处理 / 关键），仅存在多回合或筛选激活时显示。
func (a *app) discTurnFilterBar(d *discDetail, turns []discTurnSummary) {
	b := &a.disc
	cur := b.filter[d.key]
	if len(turns) == 0 && cur == "" {
		return
	}
	_, p := curPalette()
	m := L()
	attentionCount, starredCount := 0, 0
	for _, t := range turns {
		if t.Attention {
			attentionCount++
		}
		if t.Starred {
			starredCount++
		}
	}
	// 无待处理且无关键且当前未筛选时保持界面极度干净，不额外占位
	if attentionCount == 0 && starredCount == 0 && cur == "" {
		return
	}
	setFilter := func(next string) {
		if b.filter == nil {
			b.filter = map[string]string{}
		}
		if next == "" {
			delete(b.filter, d.key)
		} else {
			b.filter[d.key] = next
		}
		b.uiRev++
		a.markDiscDirty()
	}
	pill := func(key, label string, active bool, onClick func()) {
		bg := style.Transparent
		fg := style.Palette.TextMuted
		if active {
			bg = p.tint
			fg = style.Palette.Accent
		}
		btn := ui.Row().Key("dflt-"+key).Style(
			style.Height(sz(22)), style.Padding(0, 8), style.Radius(full(sz(22))),
			style.Align(style.Center), style.Background(bg),
			style.Hover(style.Background(p.wash)), hoverColorTransition, style.NoShrink(true),
		).Role(ui.RoleButton).Label(label)
		pressable(btn)
		btn.Children(func() {
			tx := smallText(label, fg, style.FontFeatures("tnum"), style.SingleLine(true))
			if active {
				tx.Style(style.FontWeight(style.Weight(fwMedium)))
			}
		})
		btn.OnClick(onClick)
	}
	ui.Row().Key("disc-filter-bar-"+d.key).Style(
		style.Padding(6, discContentInset), style.Gap(6), style.Align(style.Center),
		style.BorderWidth(0, 0, hairline, 0), style.BorderColor(p.line), style.NoShrink(true),
	).Children(func() {
		pill("all", m.DiscFilterAll(len(turns)), cur == "", func() { setFilter("") })
		if attentionCount > 0 || cur == "attention" {
			pill("attention", m.DiscFilterAttention(attentionCount), cur == "attention", func() { setFilter("attention") })
		}
		if starredCount > 0 || cur == "starred" {
			pill("starred", m.DiscFilterStarred(starredCount), cur == "starred", func() { setFilter("starred") })
		}
		ui.Spacer()
		if d.info.Lark && d.info.LarkChatType == "group" {
			larkPill := m.DiscLarkSource()
			if d.info.LarkChatName != "" {
				larkPill = d.info.LarkChatName
			}
			ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				larkIcon(smallIcon()-2, larkPill)
				mutedText(larkPill, style.SingleLine(true))
			})
		}
	})
}

// discTurnDividerRow 渲染无框极简 1px 回合分隔线（含 #N、时间、飞书来源、关键星标与紧凑状态微标）。
func (a *app) discTurnDividerRow(t discTurnSummary) {
	th, p := curPalette()
	m := L()
	lineColor := p.line
	switch t.StatusKind {
	case "active":
		lineColor = softBorder(th, p.sky)
	case "wait":
		lineColor = softBorder(th, p.honey)
	case "fail":
		lineColor = softBorder(th, style.Palette.Danger)
	}
	ui.Row().Key("tdiv-"+t.Key).Style(
		style.Padding(4, discMessagePadX, 4, discMessagePadX),
		style.Gap(8), style.Align(style.Center),
	).Children(func() {
		ui.Box().Style(style.Width(14), style.Height(hairline), style.Background(lineColor), style.NoShrink(true))
		smallText(m.DiscTurnIndex(t.Index), p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.NoShrink(true))
		if t.FromLark {
			discTag(m.DiscLarkSource(), soft(th, p.sky), p.sky, style.NoShrink(true))
		}
		mutedText(m.AppTime(t.CreatedAt.Local()), style.FontFeatures("tnum"), style.NoShrink(true))
		if t.Starred {
			styledIcon(iconStarFilled, fsSmall-1, p.honey)
		}
		if t.StatusText != "" {
			bg, fg := p.wash, style.Palette.TextMuted
			switch t.StatusKind {
			case "done":
				bg, fg = soft(th, p.sage), p.sage
			case "active":
				bg, fg = soft(th, p.sky), p.sky
			case "wait":
				bg, fg = soft(th, p.honey), p.honey
			case "fail":
				bg, fg = soft(th, style.Palette.Danger), style.Palette.Danger
			}
			badge := t.StatusText
			if t.Duration != "" {
				badge += " · " + t.Duration
			}
			discTag(badge, bg, fg, style.FontFeatures("tnum"), style.NoShrink(true))
		}
		ui.Box().Style(style.Grow(1), style.Height(hairline), style.Background(lineColor))
	})
}

// discChatterGroupRow 渲染飞书群旁听同步折叠胶囊（默认靠右收起，点击展开/收起连续同事讨论）。
func (a *app) discChatterGroupRow(grp discChatterGroup) {
	th, p := curPalette()
	m := L()
	b := &a.disc
	open := b.chatterExpanded[grp.ID]
	ui.Row().Key(grp.ID).Style(style.Padding(2, discMessagePadX), style.Justify(style.End)).Children(func() {
		pill := ui.Row().Style(
			style.Gap(6), style.Padding(4, 12), style.Radius(full(sz(24))),
			style.Background(p.card), style.BorderWidth(hairline), style.BorderColor(softBorder(th, p.sky)),
			style.Hover(style.Background(soft(th, p.sky))), hoverColorTransition, style.Align(style.Center),
		).Role(ui.RoleButton).Label(m.DiscChatterSynced(len(grp.Msgs)))
		pressable(pill)
		pill.Children(func() {
			larkIcon(smallIcon()-2, m.DiscLarkSource())
			smallText(m.DiscChatterSynced(len(grp.Msgs)), p.sky, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.NoShrink(true))
			toggleLbl := m.DiscChatterExpand()
			if open {
				toggleLbl = m.DiscChatterCollapse()
			}
			mutedText(toggleLbl, style.NoShrink(true))
			ic := iconChevron
			if open {
				ic = iconDown
			}
			styledIcon(ic, fsSmall, style.Palette.TextMuted)
		})
		pill.OnClick(func() {
			if b.d != nil {
				b.d.holdPlace()
			}
			if b.chatterExpanded == nil {
				b.chatterExpanded = map[string]bool{}
			}
			b.chatterExpanded[grp.ID] = !open
			b.uiRev++
			a.markDiscDirty()
		})
	})
}

// discAgentExecRow 将用户指令触发的未定稿/异常执行归位到左侧 Agent 全宽泳道（92% 宽幅），
// 彻底解决旧版执行卡被挤压在右侧用户气泡下方的布局割裂与套娃问题。
func (a *app) discAgentExecRow(d *discDetail, msg discMessage, xs []discExec) {
	if len(xs) == 0 {
		return
	}
	first := xs[0]
	mem := d.member(first.Member)
	roleID, agName := "", first.Agent
	if mem != nil {
		roleID = mem.BotID
		agName = cmp.Or(mem.Agent, agName)
	}
	ui.Row().Key("execleft-"+msg.ID).Style(
		style.Gap(12), style.Align(style.Start), style.Padding(4, discMessagePadX),
	).Children(func() {
		a.ensureRolesLoaded()
		a.memberRoleAvatar(roleID, agName, tileMedium())
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MaxWidth(style.Percent(82)), style.MinWidth(0)).Children(func() {
			ui.Column().Style(style.MaxWidth(discLeftCardMaxW()), style.Gap(6), style.MinWidth(0)).Children(func() {
				for _, x := range xs {
					a.execCard(d, x, len(xs) > 1 || mem != nil)
				}
			})
		})
	})
}

// discHoverActionBar 渲染固定高度的常驻「更多」操作入口（引用 / 标关键 / 复制 / 记入长期记忆统一收进菜单与右键），
// 不在悬停时动态挂载浮动按钮，确保吸底与窄窗下零布局抖动。
func (a *app) discHoverActionBar(rowEl ui.Element, hovered *ui.Signal[bool], d *discDetail, msg discMessage, archived bool, allowSaveMem bool) {
	_, p := curPalette()
	m := L()
	menuOpen := ui.NewSignal(false)
	visible := func() bool { return hovered.Get() || menuOpen.Get() }
	ui.Row().Style(style.Gap(2), style.Align(style.Center), style.MinHeight(miniBox()), style.NoShrink(true)).Children(func() {
		btn := iconButtonSized(iconMore, m.DiscMore(), miniBox(), fsSmall).Key("msg-more-" + msg.ID)
		btn.Style(style.Background(func() style.Color {
			if visible() {
				return p.wash
			}
			return style.Transparent
		}))
		pressable(btn)
		menuButton(btn, func(pm *popMenu) {
			a.populateDiscMessageMenu(pm, rowEl, d, msg, archived)
		})
		st := menuStateOf(btn)
		ui.Watch(func() bool { return st.openGenSig.Get() != 0 }, func(v, _ bool) { menuOpen.Set(v) })
		ui.OnCleanup(func() { menuOpen.Set(false) })
	})
}

func (a *app) copyDiscMessageText(target ui.Element, msg discMessage) {
	text := msg.Body
	if target.Valid() {
		if sels := target.SelectedTexts(); len(sels) > 0 {
			var parts []string
			for _, sel := range sels {
				if sel.Text != "" {
					parts = append(parts, sel.Text)
				}
			}
			if len(parts) > 0 {
				text = strings.Join(parts, "\n")
			}
		}
	}
	mygo.Clipboard.WriteText(text)
}

// --- 右侧 4-Tab 详情栏（环境 / 记忆 / 回合 / 飞书）与机器人长期记忆读写 ---

func (a *app) discInspectorTabOf(roomKey string) string {
	if tab := a.disc.insTab[roomKey]; tab != "" {
		return tab
	}
	// 默认进入「环境」Tab，第一时间可见机器人身份、执行环境、可写路径与并行/归档生命周期操作
	return "env"
}

func (a *app) setDiscInspectorTab(roomKey, tab string) {
	if a.disc.insTab == nil {
		a.disc.insTab = map[string]string{}
	}
	a.disc.insTab[roomKey] = tab
	a.disc.uiRev++
	a.markDirty()
}

func (a *app) discBotInspectorTabs(d *discDetail) string {
	_, p := curPalette()
	m := L()
	cur := a.discInspectorTabOf(d.key)
	showLark := d.info.Lark && d.info.LarkChatType == "group"
	if cur == "lark" && !showLark {
		cur = "env"
	}
	tabs := []struct{ id, label string }{
		{"env", m.DiscTabEnv()},
		{"memory", m.DiscTabMemory()},
		{"turns", m.DiscTabTurns()},
	}
	if showLark {
		tabs = append(tabs, struct{ id, label string }{"lark", m.DiscTabLark()})
	}
	ui.Row().Key("bot-ins-tabs-"+d.key).Style(
		style.Padding(2), style.Gap(2), style.Radius(rControl),
		style.Background(p.wash), style.BorderWidth(hairline), style.BorderColor(p.line),
		style.NoShrink(true),
	).Children(func() {
		for _, tb := range tabs {
			tb := tb
			active := cur == tb.id
			bg := style.Transparent
			fg := style.Palette.TextMuted
			if active {
				bg = p.card
				fg = style.Palette.Text
			}
			btn := ui.Row().Key("instab-"+tb.id).Style(
				style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(sz(24)),
				style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center),
				style.Background(bg), style.Hover(style.Background(p.fill)), hoverColorTransition,
			).Role(ui.RoleButton).Label(tb.label)
			pressable(btn)
			btn.Children(func() {
				tx := smallText(tb.label, fg, style.SingleLine(true))
				if active {
					tx.Style(style.FontWeight(style.Weight(fwMedium)))
				}
			})
			btn.OnClick(func() { a.setDiscInspectorTab(d.key, tb.id) })
		}
	})
	return cur
}

func (a *app) ensureDiscBotMemoryLoaded(botID string) {
	if botID == "" {
		return
	}
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil {
		return
	}
	if owner.disc.memCache == nil {
		owner.disc.memCache = map[string]discBotMemCache{}
	}
	st := owner.disc.memCache[botID]
	if st.loaded || st.loading {
		return
	}
	st.loading = true
	st.err = ""
	owner.disc.memCache[botID] = st
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		var memOut, soulOut struct {
			Content string `json:"content"`
		}
		errMem := client.Call(ctx, "bot.memory.get", map[string]any{"id": botID}, &memOut)
		errSoul := client.Call(ctx, "bot.soul.get", map[string]any{"id": botID}, &soulOut)
		cancel()
		owner.update(func() {
			if owner.disc.memCache == nil {
				owner.disc.memCache = map[string]discBotMemCache{}
			}
			cur := owner.disc.memCache[botID]
			cur.loading = false
			if errMem != nil {
				cur.err = errtext.Text(errMem)
			} else {
				cur.loaded = true
				cur.memory = memOut.Content
				if errSoul == nil {
					cur.soul = soulOut.Content
				}
				cur.err = ""
			}
			owner.disc.memCache[botID] = cur
			owner.disc.uiRev++
			owner.markDirty()
		})
	}()
}

func (a *app) appendDiscBotMemory(botID, note string) {
	note = strings.TrimSpace(note)
	if botID == "" || note == "" {
		return
	}
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil {
		return
	}
	if owner.disc.memCache == nil {
		owner.disc.memCache = map[string]discBotMemCache{}
	}
	st := owner.disc.memCache[botID]
	if st.saving {
		return
	}
	st.saving = true
	st.err = ""
	owner.disc.memCache[botID] = st
	owner.markDirty()
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var curOut struct {
			Content string `json:"content"`
		}
		_ = client.Call(ctx, "bot.memory.get", map[string]any{"id": botID}, &curOut)
		merged := appendRoleMemoryNote(curOut.Content, note)
		var setOut struct {
			Content string `json:"content"`
		}
		err := client.Call(ctx, "bot.memory.set", map[string]any{"id": botID, "content": merged}, &setOut)
		cancel()
		owner.update(func() {
			if owner.disc.memCache == nil {
				owner.disc.memCache = map[string]discBotMemCache{}
			}
			cur := owner.disc.memCache[botID]
			cur.saving = false
			if err != nil {
				cur.err = errtext.Text(err)
			} else {
				cur.loaded = true
				cur.memory = setOut.Content
				cur.quickDraft = ""
				cur.notice = L().DiscMemorySavedNotice()
				cur.noticeAt = time.Now()
				cur.err = ""
			}
			owner.disc.memCache[botID] = cur
			owner.disc.uiRev++
			owner.markDirty()
		})
	}()
}

// effectiveBotID 返回当前会话关联的全局机器人 ID：优先取 d.info.BotID，飞书群会话回退取首个带 BotID 的成员。
func (d *discDetail) effectiveBotID() string {
	if d == nil {
		return ""
	}
	if d.info.BotID != "" {
		return d.info.BotID
	}
	for _, m := range d.members {
		if m.RemovedAt == nil && m.BotID != "" {
			return m.BotID
		}
	}
	for _, m := range d.members {
		if m.BotID != "" {
			return m.BotID
		}
	}
	return ""
}

// discInspectorMemoryTab 渲染右侧「记忆」Tab：跨会话长期记忆 MEMORY.md（含注入预算与快速追加）、SOUL.md 原则摘要与短期本会话摘要。
func (a *app) discInspectorMemoryTab(d *discDetail, primary *discMember, archived bool) {
	th, p := curPalette()
	m := L()
	botID := d.effectiveBotID()
	if botID == "" && primary != nil {
		botID = primary.BotID
	}
	if botID != "" {
		a.ensureDiscBotMemoryLoaded(botID)
	}
	owner := a.rolesOwner()
	var st discBotMemCache
	if owner != nil && owner.disc.memCache != nil {
		st = owner.disc.memCache[botID]
	}

	if botID != "" {
		ui.Column().Key("bot-ins-memory-" + botID).Style(style.Gap(8)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				cardTitle(m.DiscMemoryTitle()).Style(style.Grow(1))
				discTag(m.DiscMemorySharedBadge(), soft(th, p.sage), p.sage, style.NoShrink(true))
			})
			// 注入预算条（与后端 maxRoleMemoryInjectBytes = 4000 对齐）
			usedBytes := len([]byte(st.memory))
			const injectLimit = 4000
			ratio := min(float32(usedBytes)/float32(injectLimit), 1)
			barColor := p.sage
			if ratio >= 0.85 {
				barColor = p.honey
			}
			ui.Column().Style(style.Gap(4)).Children(func() {
				mutedText(m.DiscMemoryBudget(humanSize(int64(usedBytes)), humanSize(injectLimit)), style.FontFeatures("tnum"))
				ui.Box().Style(style.Height(4), style.Radius(rSmall), style.Background(p.fill), style.Overflow(style.Clip)).Children(func() {
					ui.Box().Style(style.Height(4), style.Width(style.Percent(ratio*100)), style.Radius(rSmall), style.Background(barColor))
				})
			})
			if !archived && d.hostRole() {
				draftSig := ui.NewSignal(st.quickDraft)
				submitQuick := func() {
					val := strings.TrimSpace(draftSig.Peek())
					if val == "" || st.saving {
						return
					}
					a.appendDiscBotMemory(botID, val)
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						inp := fieldInputSig(draftSig, m.DiscMemoryQuickPlaceholder())
						inp.Key("mem-quick-" + botID)
						inp.OnChange(func() {
							if owner != nil {
								if owner.disc.memCache == nil {
									owner.disc.memCache = map[string]discBotMemCache{}
								}
								cur := owner.disc.memCache[botID]
								cur.quickDraft = draftSig.Peek()
								owner.disc.memCache[botID] = cur
							}
						})
						inp.OnSubmit(submitQuick)
					})
					pressable(compactButton(m.CommonSave()).Disabled(st.saving)).OnClick(submitQuick)
				})
			}
			if st.err != "" {
				smallText(st.err, style.Palette.Danger, style.LineHeight(1.35))
			} else if st.notice != "" && time.Since(st.noticeAt) < 4*time.Second {
				smallText(st.notice, p.sage, style.LineHeight(1.35))
			}
			if strings.TrimSpace(st.memory) == "" {
				mutedText(m.DiscMemoryEmpty(), style.LineHeight(1.45))
			} else {
				ui.Column().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.wash), style.Gap(4)).Selectable().Children(func() {
					mdView{size: fsSmall}.page(parseMarkdown(strings.TrimSpace(st.memory)))
				})
			}
			if d.hostRole() {
				ui.Row().Style(style.Justify(style.End)).Children(func() {
					pressable(compactButton(m.DiscMemoryEditFull()).Key("mem-edit-full")).OnClick(func() {
						a.openRolesWindowToRole(botID)
					})
				})
			}
		})

		hline()
		ui.Column().Key("bot-ins-soul-" + botID).Style(style.Gap(6)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				cardTitle(m.DiscSoulTitle()).Style(style.Grow(1))
				if d.hostRole() {
					pressable(iconButtonSized(iconPencil, m.DiscMemoryEditFull(), compactBox(), smallIcon())).OnClick(func() {
						a.openRolesWindowToRole(botID)
					})
				}
			})
			if strings.TrimSpace(st.soul) == "" {
				mutedText(m.DiscSoulEmpty(), style.LineHeight(1.45))
			} else {
				ui.Column().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.wash)).Selectable().Children(func() {
					smallText(strings.TrimSpace(st.soul), style.Palette.TextMuted, style.MaxLines(8), style.LineHeight(1.45))
				})
			}
		})
		hline()
	}

	// 短期本会话摘要（明确区分于上方跨会话长期记忆）
	a.discInspectorSummarySection(d, primary, archived)
}

// discInspectorTurnsTab 渲染右侧「回合」Tab：全会话回合目录（点击秒跳）、排队管理（支持插队）与关键消息列表。
func (a *app) discInspectorTurnsTab(d *discDetail, archived, compact bool) {
	th, p := curPalette()
	m := L()
	b := &a.disc
	_, turns := buildDiscFeedItems(d, "", b.chatterExpanded)

	_, _, queued := discSortedPendingExecs(d)
	if len(queued) > 0 {
		ui.Column().Key("bot-ins-queue-" + d.key).Style(style.Gap(6)).Children(func() {
			cardTitle(m.DiscTaskBarQueued(len(queued)))
			for _, qx := range queued {
				x := qx
				preview := ""
				if pm := d.msg(x.Message); pm != nil {
					preview = firstLineText(pm.Body)
				}
				ui.Column().Key("ins-q-"+x.ID).Style(
					style.Gap(6), style.Padding(8, 12), style.Radius(rControl),
					style.Background(p.wash), style.BorderWidth(hairline), style.BorderColor(p.line),
				).Children(func() {
					smallText(cmp.Or(preview, x.ID), style.Palette.Text, style.MaxLines(2), style.LineHeight(1.35))
					if !archived && d.mine(x.Owner) {
						ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
							if d.isFirstPendingForMember(x.Member, x.ID) {
								if prev := d.activeExecForMember(x.Member, x.ID); prev != nil && prev.State != "starting" {
									prevID := prev.ID
									pressable(compactAccentButton(m.DiscQueuePreempt()).Key("ins-preempt-" + x.ID)).OnClick(func() {
										go a.discussionRequest().discCall("discussion.interrupt_prev", map[string]any{"execution": x.ID, "prevExec": prevID})
									})
								}
							}
							pressable(compactButton(m.CommonCancel()).Key("ins-qcancel-" + x.ID)).OnClick(func() {
								go a.discussionRequest().discCall("discussion.cancel", map[string]any{"execution": x.ID})
							})
						})
					}
				})
			}
		})
		hline()
	}

	ui.Column().Key("bot-ins-turns-" + d.key).Style(style.Gap(8)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			cardTitle(m.DiscTurnsTitle()).Style(style.Grow(1))
			smallText(fmt.Sprint(len(turns)), p.faint, style.FontFeatures("tnum"))
		})
		if len(turns) == 0 {
			mutedText(m.DiscTurnsEmpty(), style.LineHeight(1.45))
		} else {
			for i := len(turns) - 1; i >= 0; i-- {
				t := turns[i]
				borderCol := p.line
				stCol := style.Palette.TextMuted
				switch t.StatusKind {
				case "done":
					stCol = p.sage
				case "active":
					borderCol, stCol = softBorder(th, p.sky), p.sky
				case "wait":
					borderCol, stCol = softBorder(th, p.honey), p.honey
				case "fail":
					borderCol, stCol = softBorder(th, style.Palette.Danger), style.Palette.Danger
				}
				card := ui.Column().Key("tnav-"+t.Key).Style(
					style.Gap(4), style.Padding(8, 12), style.Radius(rControl),
					style.Background(p.card), style.BorderWidth(hairline), style.BorderColor(borderCol),
					style.Hover(style.Background(p.wash)), hoverColorTransition,
				).Role(ui.RoleButton)
				pressable(card)
				card.Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						smallText(m.DiscTurnIndex(t.Index), p.faint, style.Font(monoFont), style.FontFeatures("tnum"))
						if t.FromLark {
							discTag(m.DiscLarkSource(), soft(th, p.sky), p.sky)
						}
						if t.Starred {
							styledIcon(iconStarFilled, fsSmall-1, p.honey)
						}
						ui.Spacer()
						if t.StatusText != "" {
							smallText(t.StatusText, stCol, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
						}
					})
					smallText(t.Title, style.Palette.Text, style.MaxLines(2), style.LineHeight(1.35))
				})
				card.OnClick(func() {
					if compact {
						b.panel = false
					}
					if b.filter[d.key] != "" {
						delete(b.filter, d.key)
					}
					a.discJump(d, t.PromptID, 0)
					a.markDirty()
				})
			}
		}
	})

	if len(d.keyMsgs) > 0 {
		hline()
		a.discInspectorKeyMessages(d, archived, compact)
	}
}

// discInspectorLarkTab 渲染飞书群会话专属「飞书」Tab：群绑定信息与入站旁听同步开关。
func (a *app) discInspectorLarkTab(d *discDetail) {
	_, p := curPalette()
	m := L()
	ui.Column().Key("bot-ins-lark-" + d.key).Style(style.Gap(8)).Children(func() {
		cardTitle(m.DiscLarkSyncTitle())
		if d.info.LarkChatName != "" {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				larkIcon(smallIcon(), d.info.LarkChatName)
				bodyText(d.info.LarkChatName, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			})
		}
		syncSig := ui.NewSignal(d.info.LarkSyncChatter)
		ui.Column().Style(style.Gap(6), style.Padding(12), style.Radius(rControl), style.Background(p.wash)).Children(func() {
			ui.Checkbox(syncSig, m.DiscLarkSyncChatterLabel()).Key("lark-sync-chatter-" + d.key).OnChange(func() {
				next := syncSig.Peek()
				d.info.LarkSyncChatter = next
				a.setDiscLarkSyncChatter(d.key, next)
			})
			mutedText(m.DiscLarkSyncChatterHint(), style.LineHeight(1.4))
		})
		ui.Column().Style(style.Gap(4), style.Padding(12), style.Radius(rControl), style.Background(p.wash)).Children(func() {
			mutedText(m.DiscLarkSyncOutboundHint(), style.LineHeight(1.45))
		})
	})
}

func (a *app) setDiscLarkSyncChatter(discKey string, on bool) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || discKey == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		err := owner.c.Call(ctx, "lark.chat.sync.set", map[string]any{
			"discussion":       discKey,
			"syncGroupChatter": on,
		}, nil)
		cancel()
		owner.update(func() {
			if err != nil {
				owner.err = errtext.Text(err)
			} else {
				owner.err = ""
				if cur := owner.discDetailFor(discKey); cur != nil {
					cur.info.LarkSyncChatter = on
				}
			}
			owner.disc.uiRev++
			owner.markDirty()
		})
	}()
}
