package app

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/locales"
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
	Sender     string    // 触发人显示名（供非相邻回复合成引用条）
	CreatedAt  time.Time // 回合开始时间
	FromLark   bool      // 是否来自飞书群同事消息
	Silent     bool      // 是否为 NO_REPLY 静默跳过回合
	Starred    bool      // 回合内是否包含关键消息
	Attention  bool      // 回合内是否待审批、待回答、同目录冲突、阻塞或失败待重试
	Active     bool      // 回合内是否正在执行
	StatusText string    // 分隔线右侧紧凑状态文案
	StatusKind string    // "done" | "active" | "wait" | "fail" | "silent" | ""
	Duration   string    // 紧凑耗时
	ActiveExec *discExec // 当前进行中的执行（用于分隔线与执行卡实时同秒跳动）
	MsgIDs     []string  // 归属本回合的消息 ID（便于精确过滤与跳转）
}

// discChatterGroup 表示连续未触发执行的飞书旁听群聊消息分组（默认收起成胶囊，展开后靠右展示）。
type discChatterGroup struct {
	ID   string
	Msgs []discMessage
}

// discSilentGroup 表示连续或单条以 NO_REPLY 静默结束的飞书回合分组（默认收起成胶囊，展开仅显示原消息与静默耗时）。
type discSilentGroup struct {
	ID     string
	Turns  []discTurnSummary
	MsgIDs []string
}

// feishuDisplayQuote 表示从飞书入站信封或交错回合里解析出的结构化引用摘要（仅用于 UI 展示与点击跳转，不改动库内原文）。
type feishuDisplayQuote struct {
	TargetID   string // 同讨论内目标消息 ID（交错回复合成引用时直接赋值）
	MsgID      string
	Author     string
	Title      string
	Text       string
	TurnKey    string // 非空时引用作者前缀按响应式回合序号渲染，避免前插旧页触发本行重建
	TurnSender string
}

// feishuDisplayMsg 表示剥离飞书机器元信息（[Feishu ...] / [Feishu User Persona Mode] / <user_chat_style> / [Recent group messages ...] / [Quoted message ...] / <card>）后的可读展示结构。
type feishuDisplayMsg struct {
	FromFeishu     bool
	HasPersona     bool
	IsOwnerPersona bool
	IsGateRetry    bool
	Sender         string
	Quote          *feishuDisplayQuote
	Body           string
}

// managedSubtaskNotice 表示由 deliverOriginTaskResult 投递回讨论的托管子任务回传消息，
// 解析后以中性系统回传卡片展示，不再冒充右侧人类消息气泡或裸露英文系统指令。
type managedSubtaskNotice struct {
	TaskID  string
	Status  string // done | failed | exited | stopped
	Title   string
	Summary string
	Report  string
}

// parseManagedSubtaskBody 解析以 `[Managed subtask <id> <status>]` 开头的托管子任务回传正文，
// 提取标题、摘要与报告路径，并剔除仅供主会话 Agent 阅读的英文末尾指令与内部飞书 message_id。
func parseManagedSubtaskBody(raw string) (managedSubtaskNotice, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "[Managed subtask ") {
		return managedSubtaskNotice{}, false
	}
	firstLine, rest, _ := strings.Cut(s, "\n")
	head := strings.TrimSpace(firstLine)
	if !strings.HasSuffix(head, "]") {
		return managedSubtaskNotice{}, false
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(head, "[Managed subtask "), "]"))
	fields := strings.Fields(inner)
	if len(fields) != 2 || !strings.HasPrefix(fields[0], "k_") {
		return managedSubtaskNotice{}, false
	}
	status := strings.ToLower(fields[1])
	switch status {
	case "done", "failed", "exited", "stopped":
	default:
		return managedSubtaskNotice{}, false
	}
	n := managedSubtaskNotice{
		TaskID: fields[0],
		Status: status,
	}
	inSummary := false
	var summaryLines []string
	for rest != "" {
		line, next, _ := strings.Cut(rest, "\n")
		rest = next
		trimmed := strings.TrimSpace(line)
		switch {
		case !inSummary && strings.HasPrefix(trimmed, "Title:"):
			n.Title = strings.TrimSpace(strings.TrimPrefix(trimmed, "Title:"))
		case !inSummary && strings.HasPrefix(trimmed, "Origin Feishu message_id:"):
			// 内部飞书回帖锚点不展示给人类
		case strings.HasPrefix(trimmed, "Report file:"):
			inSummary = false
			n.Report = strings.TrimSpace(strings.TrimPrefix(trimmed, "Report file:"))
		case strings.HasPrefix(trimmed, "Read the report above and output the final Feishu Card"):
			inSummary = false
		case !inSummary && trimmed == "Summary:":
			inSummary = true
		case inSummary:
			summaryLines = append(summaryLines, line)
		}
	}
	n.Summary = strings.TrimSpace(strings.Join(summaryLines, "\n"))
	return n, true
}

// extractFeishuMetaSender 从 [Feishu ... sender=xxx] 首行提取人类可读的发送者姓名（兼容带空格姓名，防空值吃后续字段，过滤裸 open_id/app_id）。
func extractFeishuMetaSender(head string) string {
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(head), "[Feishu "), "]"))
	if inner == "" {
		return ""
	}
	idx := -1
	if strings.HasPrefix(inner, "sender=") {
		idx = 0
	} else if pos := strings.Index(inner, " sender="); pos >= 0 {
		idx = pos + 1
	} else if pos := strings.Index(inner, "\tsender="); pos >= 0 {
		idx = pos + 1
	}
	if idx < 0 {
		return ""
	}
	rawVal := inner[idx+len("sender="):]
	// sender= 后紧跟空白视为空值，避免误把下一个 key=value 字段当成姓名
	if rawVal == "" || rawVal[0] == ' ' || rawVal[0] == '\t' {
		return ""
	}
	val := rawVal
	// 若 sender= 后面还有其他 key=value（历史或扩展字段），截断至下个字段前（同时识别空格与制表符）
	for i := 0; i < len(val); i++ {
		if val[i] != ' ' && val[i] != '\t' {
			continue
		}
		rest := strings.TrimLeft(val[i+1:], " \t")
		eq := strings.IndexByte(rest, '=')
		if eq > 0 {
			key := rest[:eq]
			isKey := true
			for j := 0; j < len(key); j++ {
				ch := key[j]
				if !((ch >= 'a' && ch <= 'z') || ch == '_') {
					isKey = false
					break
				}
			}
			if isKey {
				val = val[:i]
				break
			}
		}
	}
	val = strings.TrimSpace(val)
	if val == "" || strings.ContainsRune(val, '=') {
		return ""
	}
	if (strings.HasPrefix(val, "ou_") || strings.HasPrefix(val, "on_") || strings.HasPrefix(val, "cli_")) &&
		!strings.ContainsAny(val, " \t") && len(val) >= 12 {
		return ""
	}
	return val
}

// parseFeishuDisplayBody 将飞书入站给 Agent 的上下文信封解析为干净的人类可读正文与结构化引用预览，
// 避免原始 [Feishu chat_id=...] 或引用卡片闭合标签 </card> 直接裸露在聊天气泡中。
func parseFeishuDisplayBody(raw string) feishuDisplayMsg {
	s := strings.TrimSpace(raw)
	if s == "" {
		return feishuDisplayMsg{}
	}
	res := feishuDisplayMsg{Body: s}
	// 1. 剥离首部 [Feishu ...] 元信息头（保留 [Feishu User Persona Mode] 交由下方整块剥离）
	for strings.HasPrefix(s, "[Feishu ") && !strings.HasPrefix(s, "[Feishu User Persona Mode]") {
		nl := strings.IndexByte(s, '\n')
		if nl < 0 {
			res.FromFeishu = true
			if res.Sender == "" {
				res.Sender = extractFeishuMetaSender(s)
			}
			s = ""
			break
		}
		head := strings.TrimSpace(s[:nl])
		if strings.HasSuffix(head, "]") {
			res.FromFeishu = true
			if res.Sender == "" {
				res.Sender = extractFeishuMetaSender(head)
			}
			s = strings.TrimLeft(s[nl+1:], "\r\n")
		} else {
			break
		}
	}
	// 2. 循环剥离紧随其后的 [Feishu User Persona Mode]（含 <user_chat_style>）、[Auto-triage]、[Recent group messages (...)] 与 [Quoted message ...] 上下文块
	for {
		s = strings.TrimLeft(s, "\r\n")
		if strings.HasPrefix(s, "[Feishu User Persona Mode]") {
			res.FromFeishu = true
			res.HasPersona = true
			if next, isOwnerPersona, ok := stripFeishuUserPersonaBlock(s); ok {
				if isOwnerPersona {
					res.IsOwnerPersona = true
				}
				s = next
				continue
			}
			break
		}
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
	// 3. 标记门禁自动重写内部提示，清理顶层飞书卡片 XML 与行内附件/富文本标签
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "[stop-slop gate retry ") {
		res.IsGateRetry = true
	}
	if cardText, ok := extractFeishuCardBodyText(trimmed); ok {
		trimmed = cardText
	}
	s = cleanFeishuInlineTags(trimmed)
	if s == "" && !res.FromFeishu {
		res.Body = strings.TrimSpace(raw)
		return res
	}
	res.Body = s
	return res
}

// extractFeishuCardBodyText 将飞书消息正文里的顶层 <card title="...">...</card>（含被截断未闭合场景）
// 提取为可读纯文本，避免在引用条、回合标题或排队预览中裸露原始 XML 标签。
func extractFeishuCardBodyText(s string) (string, bool) {
	if !strings.HasPrefix(s, "<card") {
		return "", false
	}
	if len(s) > len("<card") {
		next := s[len("<card")]
		if next != ' ' && next != '\t' && next != '>' && next != '\n' && next != '\r' {
			return "", false
		}
	}
	chunk := s
	after := ""
	if endTag := strings.Index(s, "</card>"); endTag >= 0 {
		chunk = s[:endTag]
		after = strings.TrimSpace(s[endTag+len("</card>"):])
	}
	title := extractXMLAttr(chunk, "title")
	subtitle := extractXMLAttr(chunk, "subtitle")
	inner := ""
	if gt := strings.IndexByte(chunk, '>'); gt >= 0 {
		inner = strings.TrimSpace(chunk[gt+1:])
	}
	var parts []string
	if title != "" {
		parts = append(parts, title)
	}
	if subtitle != "" && subtitle != title {
		parts = append(parts, subtitle)
	}
	if inner != "" {
		parts = append(parts, inner)
	}
	if after != "" {
		parts = append(parts, after)
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "\n"), true
}

// stripFeishuUserPersonaBlock 剥离个人飞书分身注入的 [Feishu User Persona Mode] 英文指令行与可选 <user_chat_style>...</user_chat_style> 块。
// 严格按固定前缀逐行跳过，避免误吞紧随其后的同事消息；<user_chat_style> 必须按字面闭合标签截断（跳过内部转义的 &lt;/user_chat_style&gt; 与空行）。
func stripFeishuUserPersonaBlock(s string) (string, bool, bool) {
	nl := strings.IndexByte(s, '\n')
	if nl < 0 {
		return "", false, true
	}
	rest := strings.TrimLeft(s[nl+1:], "\r\n")
	isOwnerPersona := false
	for rest != "" {
		line, after, hasNL := strings.Cut(rest, "\n")
		tl := strings.TrimSpace(line)
		if strings.HasPrefix(tl, "The incoming message is ") ||
			strings.HasPrefix(tl, "Draft a concise plain-text Feishu reply ") ||
			strings.HasPrefix(tl, "If colleagues are chatting with each other") {
			if strings.HasPrefix(tl, "The incoming message is a direct instruction from the local owner") {
				isOwnerPersona = true
			}
			if !hasNL {
				return "", isOwnerPersona, true
			}
			rest = strings.TrimLeft(after, "\r\n")
			continue
		}
		break
	}
	rest = strings.TrimLeft(rest, "\r\n")
	if strings.HasPrefix(rest, "<user_chat_style") {
		endTag := strings.Index(rest, "</user_chat_style>")
		if endTag < 0 {
			// 未闭合时保守停在 <user_chat_style 处，避免误删被截断的用户正文
			return rest, isOwnerPersona, false
		}
		rest = strings.TrimLeft(rest[endTag+len("</user_chat_style>"):], "\r\n")
	}
	return rest, isOwnerPersona, true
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
	s = replaceFeishuImageTokens(s, "🖼 image")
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

// replaceFeishuImageTokens 将飞书裸图片占位（[Image: img_...] 与 ![...](img_...)）替换为友好文本或空串。
func replaceFeishuImageTokens(s, repl string) string {
	if !strings.Contains(s, "img_") {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "[Image: img_") {
			if end := strings.IndexByte(s[i:], ']'); end > 0 {
				out.WriteString(repl)
				i += end + 1
				continue
			}
		}
		if strings.HasPrefix(s[i:], "![") {
			if mid := strings.Index(s[i:], "](img_"); mid > 0 && mid < 48 {
				if end := strings.IndexByte(s[i+mid+2:], ')'); end > 0 && end < 128 {
					out.WriteString(repl)
					i += mid + 2 + end + 1
					continue
				}
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

// stripFeishuImagePlaceholders 在消息已附带真实图片附件时，剥离正文里冗余的裸图片占位行，避免附件图上方再多一行 "🖼 image"。
func stripFeishuImagePlaceholders(s string) string {
	s = replaceFeishuImageTokens(s, "")
	var kept []string
	for _, line := range strings.Split(s, "\n") {
		tl := strings.TrimSpace(line)
		if tl == "" || tl == "🖼 image" {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// isDiscNoReplyBody 判断飞书自主分流轮次的回复是否为静默哨兵（与 internal/lark/gateway.go:isNoReplyBody 保持一致）。
func isDiscNoReplyBody(body string) bool {
	s := strings.TrimSpace(body)
	s = strings.Trim(s, "`")
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	u := strings.ToUpper(s)
	if !strings.HasPrefix(u, "NO_REPLY") {
		return false
	}
	rest := u[len("NO_REPLY"):]
	if rest == "" || rest == "." {
		return true
	}
	r, size := utf8.DecodeRuneInString(rest)
	switch r {
	case 0x3002: // 全角句号
		return len(rest) == size
	case ':', 0xff1a, 0xff08, '\n': // 半/全角冒号、全角左括号、换行
		return true
	case ' ':
		return strings.HasPrefix(rest, " -") || strings.HasPrefix(rest, " (")
	default:
		return false
	}
}

// isDiscLarkPeerMessage 判断该消息是否为飞书群同步进来的同事发言（区别于本机主人自己）。
func isDiscLarkPeerMessage(msg discMessage) bool {
	return strings.HasPrefix(msg.AuthorID, "lark:")
}

// isManagedSubtaskMessage 仅在系统回传消息（非飞书同事发言、非外部卡片）且正文符合严格头部格式时返回 true。
func isManagedSubtaskMessage(msg discMessage) (managedSubtaskNotice, bool) {
	if msg.Kind != "user" || msg.Card != nil || isDiscLarkPeerMessage(msg) {
		return managedSubtaskNotice{}, false
	}
	return parseManagedSubtaskBody(msg.Body)
}

// isDiscAgentSide 判断该消息是否归属左侧「Agent / 系统卡片」泳道；其余人类消息归右侧泳道。
func isDiscAgentSide(msg discMessage) bool {
	if msg.Card != nil {
		return true
	}
	if _, ok := isManagedSubtaskMessage(msg); ok {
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
// 已落到后续可见回复上的已完成轮次由回复顶部的 discReplyTraceSection 承接，避免上下双入口。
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
		turnIdx      int // -1 表示旁听/独立外部卡片
		isTurnPrompt bool
		isNoReply    bool
		superseded   bool
		items        []discListItem
	}
	type turnMeta struct {
		hasReply       bool
		allNoReply     bool
		hasNonReplySub bool
		hasDraftAttach bool
	}

	var entries []rawEntry
	var turns []discTurnSummary
	var tmetas []turnMeta
	execToTurn := map[string]int{}
	qToTurn := map[string]int{}
	turnByMsg := map[string]int{}

	// 建立被重试替代的执行索引与每条消息对应的全部执行（含历史旧轮次），确保旧草稿与重试回复仍能归属原回合。
	supersededExecs := map[string]bool{}
	allExecsByMsg := map[string][]discExec{}
	for _, x := range d.execs {
		if x.RetryOf != "" {
			supersededExecs[x.RetryOf] = true
		}
		if x.Message != "" {
			allExecsByMsg[x.Message] = append(allExecsByMsg[x.Message], x)
		}
	}

	// 预先为每个带待审批权限或终端等待态的执行建立索引，确保待处理回合稳定标为 attention。
	execHasPerm := map[string]bool{}
	for _, perm := range d.perms {
		if perm.ExecID != "" {
			execHasPerm[perm.ExecID] = true
		}
	}
	execLiveWaiting := map[string]bool{}
	for _, x := range d.execs {
		if !execHasPerm[x.ID] && d.isExecLiveWaiting(x) {
			execLiveWaiting[x.ID] = true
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
				tm := &tmetas[tidx]
				t.MsgIDs = append(t.MsgIDs, msg.ID)
				if msg.KeyAt != nil {
					t.Starred = true
				}
				if msg.Kind == "question" {
					tm.hasNonReplySub = true
					qToTurn[msg.Question] = tidx
					if !answered(d, msg) && d.execs[msg.Execution].State == "waiting" {
						t.Attention = true
						t.StatusKind = "wait"
						t.StatusText = m.DiscExecWaiting()
					}
				} else if msg.Kind == "delegate" {
					tm.hasNonReplySub = true
				}
				isNoReply := false
				isSuperseded := false
				if msg.Kind == "reply" {
					if msg.Outcome == "failed" {
						t.Attention = true
						t.StatusKind = "fail"
						t.StatusText = m.CommonFailed()
					}
					if len(msg.Attachments) > 0 || msg.Report != "" || msg.Card != nil {
						tm.hasDraftAttach = true
					}
					isNoReply = msg.Outcome != "failed" && len(msg.Attachments) == 0 && msg.Report == "" && msg.Card == nil && isDiscNoReplyBody(msg.Body)
					isSuperseded = msg.Execution != "" && supersededExecs[msg.Execution] && !isNoReply && msg.KeyAt == nil
					if !tm.hasReply {
						tm.hasReply = true
						tm.allNoReply = isNoReply
					} else if !isNoReply {
						tm.allNoReply = false
					}
				}
				entries = append(entries, rawEntry{
					turnIdx:    tidx,
					isNoReply:  isNoReply,
					superseded: isSuperseded,
					items:      []discListItem{{kind: "msg", msg: msg, turnIdx: tidx}},
				})
				continue
			}
			// 孤立的历史回复/提问（翻页截断了父消息）：直接展示不丢消息
			entries = append(entries, rawEntry{turnIdx: -1, items: []discListItem{{kind: "msg", msg: msg}}})
			continue
		}

		if msg.Kind == "answer" {
			if tidx, ok := qToTurn[msg.Question]; ok {
				t := &turns[tidx]
				tmetas[tidx].hasNonReplySub = true
				t.MsgIDs = append(t.MsgIDs, msg.ID)
				if msg.KeyAt != nil {
					t.Starred = true
				}
				entries = append(entries, rawEntry{
					turnIdx: tidx,
					items:   []discListItem{{kind: "msg", msg: msg, turnIdx: tidx}},
				})
				continue
			}
		}

		parsed := parseFeishuDisplayBody(msg.Body)
		// 2.5 历史 stop-slop 门禁自动重写假回合：不单起人类回合，归并回其对应的前序回合（优先找上一个刚产出非 NO_REPLY 回复的回合）
		if msg.Kind == "user" && parsed.IsGateRetry && len(turns) > 0 {
			parentIdx := len(turns) - 1
			for ei := len(entries) - 1; ei >= 0; ei-- {
				e := &entries[ei]
				if e.turnIdx >= 0 && len(e.items) == 1 && e.items[0].kind == "msg" && e.items[0].msg.Kind == "reply" && !e.isNoReply {
					parentIdx = e.turnIdx
					if e.items[0].msg.KeyAt == nil {
						e.superseded = true
					}
					break
				}
			}
			if msg.Execution != "" {
				execToTurn[msg.Execution] = parentIdx
			}
			for _, ax := range allExecsByMsg[msg.ID] {
				execToTurn[ax.ID] = parentIdx
			}
			turns[parentIdx].MsgIDs = append(turns[parentIdx].MsgIDs, msg.ID)
			continue
		}

		// 2.6 托管子任务回传消息（[Managed subtask ...]）：不另起人类回合，优先并入原报障回合；
		// 同时将其关联的新执行更新到原回合状态（含实时运行计时与左侧执行卡）。
		if _, isSubtask := isManagedSubtaskMessage(msg); isSubtask {
			xs := d.execsFor(msg.ID, msg.targetList())
			parentIdx := -1
			if msg.Quote != "" {
				if tidx, ok := turnByMsg[msg.Quote]; ok {
					parentIdx = tidx
				}
			}
			var leftExecs []discExec
			for _, x := range xs {
				if execNeedsLeftRow(d, x) {
					leftExecs = append(leftExecs, x)
				}
			}
			subItems := make([]discListItem, 0, 1+len(leftExecs))
			subItems = append(subItems, discListItem{kind: "msg", msg: msg, turnIdx: parentIdx})
			if len(leftExecs) > 0 {
				subItems = append(subItems, discListItem{
					kind:  "exec_left",
					msg:   msg,
					execs: leftExecs,
				})
			}
			if parentIdx >= 0 {
				t := &turns[parentIdx]
				tmetas[parentIdx].hasNonReplySub = true
				t.MsgIDs = append(t.MsgIDs, msg.ID)
				if msg.KeyAt != nil {
					t.Starred = true
				}
				if msg.Execution != "" {
					execToTurn[msg.Execution] = parentIdx
				}
				for _, ax := range allExecsByMsg[msg.ID] {
					execToTurn[ax.ID] = parentIdx
				}
				for _, x := range xs {
					execToTurn[x.ID] = parentIdx
					if dur := formatExecDurationPure(x); dur != "" {
						t.Duration = dur
					}
					if execDurationRunning(x) {
						xc := x
						t.ActiveExec = &xc
					}
					switch x.State {
					case "running", "starting":
						t.Active = true
						if execHasPerm[x.ID] {
							t.Attention = true
							t.StatusKind = "wait"
							t.StatusText = m.DiscPermRequired()
						} else if execLiveWaiting[x.ID] {
							t.Attention = true
							t.StatusKind = "wait"
							t.StatusText = m.TermPending()
						} else {
							t.Attention = false
							t.StatusKind = "active"
							t.StatusText = m.CommonInProgress()
						}
					case "waiting", "held", "blocked":
						t.Active = false
						t.ActiveExec = nil
						t.Attention = true
						t.StatusKind = "wait"
						t.StatusText, _ = execStatus(m, x)
					case "failed", "interrupted":
						t.Active = false
						t.ActiveExec = nil
						t.Attention = true
						t.StatusKind = "fail"
						t.StatusText, _ = execStatus(m, x)
					case "stopped", "cancelled":
						t.Active = false
						t.ActiveExec = nil
						mem := d.member(x.Member)
						if d.writable() && mem != nil && mem.RemovedAt == nil && !retried(d, x) {
							t.Attention = true
							t.StatusKind = "fail"
						} else {
							t.StatusKind = ""
						}
						t.StatusText, _ = execStatus(m, x)
					case "queued":
						if !t.Active {
							t.StatusKind = "wait"
							t.StatusText = m.DiscExecQueued()
						}
					case "done":
						t.Active = false
						t.ActiveExec = nil
						t.Attention = false
						t.StatusKind = "done"
						t.StatusText = m.CommonDone()
					}
				}
			}
			entries = append(entries, rawEntry{turnIdx: parentIdx, items: subItems})
			continue
		}

		// 3. 人类指令（触发执行或普通发言）：起新回合（极简 1px 分隔线）
		xs := d.execsFor(msg.ID, msg.targetList())
		tidx := len(turns)
		sender := strings.TrimSpace(msg.AuthorName)
		if sender == "" {
			sender = parsed.Sender
		}
		summary := discTurnSummary{
			Index:     tidx + 1,
			Key:       msg.ID,
			PromptID:  msg.ID,
			Title:     cmp.Or(firstLineText(msg.Body), m.DiscNoMessagesHint()),
			Sender:    sender,
			CreatedAt: msg.CreatedAt,
			FromLark:  isDiscLarkPeerMessage(msg) || parsed.FromFeishu,
			Starred:   msg.KeyAt != nil,
			MsgIDs:    []string{msg.ID},
		}
		if msg.Execution != "" {
			execToTurn[msg.Execution] = tidx
		}
		for _, ax := range allExecsByMsg[msg.ID] {
			execToTurn[ax.ID] = tidx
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
			if execDurationRunning(x) {
				xc := x
				summary.ActiveExec = &xc
			}
			switch x.State {
			case "running", "starting":
				summary.Active = true
				if execHasPerm[x.ID] {
					summary.Attention = true
					summary.StatusKind = "wait"
					summary.StatusText = m.DiscPermRequired()
				} else if execLiveWaiting[x.ID] {
					summary.Attention = true
					summary.StatusKind = "wait"
					summary.StatusText = m.TermPending()
				} else if summary.StatusKind != "wait" {
					summary.StatusKind = "active"
					summary.StatusText = m.CommonInProgress()
				}
			case "waiting", "held", "blocked":
				summary.Attention = true
				summary.StatusKind = "wait"
				summary.StatusText, _ = execStatus(m, x)
			case "failed", "interrupted":
				summary.Attention = true
				summary.StatusKind = "fail"
				summary.StatusText, _ = execStatus(m, x)
			case "stopped", "cancelled":
				mem := d.member(x.Member)
				if d.writable() && mem != nil && mem.RemovedAt == nil && !retried(d, x) {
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
		tmetas = append(tmetas, turnMeta{})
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
		entries = append(entries, rawEntry{turnIdx: tidx, isTurnPrompt: true, items: turnItems})
	}
	flushChatter()

	// 标记 NO_REPLY 静默回合，并收集各回合被门禁重写替代的旧草稿（仅当同回合存在后续最终回复时折叠）。
	turnHasFinalReply := make([]bool, len(turns))
	turnSupersededDrafts := make([][]discMessage, len(turns))
	for i := range turns {
		t := &turns[i]
		tm := tmetas[i]
		if t.FromLark && !t.Active && !t.Attention && !t.Starred &&
			!tm.hasNonReplySub && !tm.hasDraftAttach && tm.hasReply && tm.allNoReply {
			t.Silent = true
			t.StatusKind = "silent"
			t.StatusText = m.DiscTurnSilent()
		}
	}
	for _, e := range entries {
		if e.turnIdx < 0 || len(e.items) != 1 || e.items[0].kind != "msg" || e.items[0].msg.Kind != "reply" {
			continue
		}
		if e.superseded {
			turnSupersededDrafts[e.turnIdx] = append(turnSupersededDrafts[e.turnIdx], e.items[0].msg)
		} else if !e.isNoReply {
			turnHasFinalReply[e.turnIdx] = true
		}
	}

	// 二遍组装最终虚拟列表项：
	// 1. 过滤待处理/关键；
	// 2. 连续（含单条）静默回合折进 silent_group 胶囊（展开仅显触发消息与静默分隔线，隐藏字面 NO_REPLY 气泡）；
	// 3. 被门禁重写替代的旧草稿收拢到最终回复气泡顶部折叠区；
	// 4. 视觉不相邻且未带 Quote 的 reply/question 自动注入可点击的回合归属引用条。
	out := make([]discListItem, 0, len(entries)*2+2)
	type silentEntry struct {
		turnIdx int
		items   []discListItem
	}
	var silentBuf []silentEntry
	lastVisualTurn := -1
	attachedDrafts := make([]bool, len(turns))

	flushSilent := func() {
		if len(silentBuf) == 0 {
			return
		}
		first := turns[silentBuf[0].turnIdx]
		grp := discSilentGroup{
			ID:    "silent-" + first.PromptID,
			Turns: make([]discTurnSummary, 0, len(silentBuf)),
		}
		for _, se := range silentBuf {
			t := turns[se.turnIdx]
			grp.Turns = append(grp.Turns, t)
			grp.MsgIDs = append(grp.MsgIDs, t.MsgIDs...)
		}
		out = append(out, discListItem{kind: "silent_group", silentGroup: grp})
		if expandedChatter[grp.ID] {
			for _, se := range silentBuf {
				for _, it := range se.items {
					if it.hasTurnHeader {
						t := turns[it.turnIdx]
						it.turnHeader = &t
					}
					out = appendDiscFeedItem(d, out, it)
				}
			}
		}
		silentBuf = nil
		lastVisualTurn = -1
	}

	for _, e := range entries {
		if filter != "" {
			if e.turnIdx < 0 {
				if filter == "starred" && len(e.items) == 1 && e.items[0].kind == "msg" && e.items[0].msg.KeyAt != nil {
					out = appendDiscFeedItem(d, out, e.items[0])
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
		// 静默回合：触发消息归入 silent_group 胶囊，NO_REPLY 气泡直接隐藏
		if e.turnIdx >= 0 && turns[e.turnIdx].Silent {
			if e.isNoReply {
				continue
			}
			if e.isTurnPrompt {
				silentBuf = append(silentBuf, silentEntry{turnIdx: e.turnIdx, items: e.items})
				continue
			}
		}
		// 被门禁重写替代的旧草稿：若本回合已有后续最终回复，收拢进最终回复而不独立成行
		if e.turnIdx >= 0 && e.superseded && turnHasFinalReply[e.turnIdx] {
			continue
		}
		flushSilent()
		for _, it := range e.items {
			if it.hasTurnHeader {
				t := turns[it.turnIdx]
				it.turnHeader = &t
			}
			if it.kind == "msg" && e.turnIdx >= 0 && (it.msg.Kind == "reply" || it.msg.Kind == "question") {
				if it.msg.Kind == "reply" && !attachedDrafts[e.turnIdx] && len(turnSupersededDrafts[e.turnIdx]) > 0 {
					it.supersededDrafts = turnSupersededDrafts[e.turnIdx]
					attachedDrafts[e.turnIdx] = true
				}
				if it.msg.Quote == "" && lastVisualTurn != e.turnIdx {
					t := turns[e.turnIdx]
					author := m.DiscTurnIndex(t.Index)
					if t.Sender != "" {
						author = m.DiscTurnIndex(t.Index) + " · " + t.Sender
					}
					it.syntheticQuote = &feishuDisplayQuote{
						TargetID:   t.PromptID,
						Author:     author,
						Text:       t.Title,
						TurnKey:    t.Key,
						TurnSender: t.Sender,
					}
				}
			}
			out = appendDiscFeedItem(d, out, it)
		}
		if e.turnIdx >= 0 {
			lastVisualTurn = e.turnIdx
		} else {
			lastVisualTurn = -1
		}
	}
	flushSilent()
	if d.moreAfter {
		out = append(out, discListItem{kind: "newer"})
	}
	return out, turns
}

type discFilterBarKey struct {
	show           bool
	cur            string
	visibleCount   int
	attentionCount int
	starredCount   int
	larkGroup      bool
	larkChatName   string
}

func discFilterBarState(d *discDetail, cur string, turns []discTurnSummary) discFilterBarKey {
	if d == nil || (len(turns) == 0 && cur == "") {
		return discFilterBarKey{}
	}
	visibleCount, attentionCount, starredCount := 0, 0, 0
	for _, t := range turns {
		if !t.Silent {
			visibleCount++
		}
		if t.Attention {
			attentionCount++
		}
		if t.Starred {
			starredCount++
		}
	}
	if visibleCount == 0 {
		visibleCount = len(turns)
	}
	if attentionCount == 0 && starredCount == 0 && cur == "" {
		return discFilterBarKey{}
	}
	return discFilterBarKey{
		show:           true,
		cur:            cur,
		visibleCount:   visibleCount,
		attentionCount: attentionCount,
		starredCount:   starredCount,
		larkGroup:      d.info.Lark && d.info.LarkChatType == "group",
		larkChatName:   d.info.LarkChatName,
	}
}

func (a *app) discTurnFilterBarState(d *discDetail, st discFilterBarKey) {
	if !st.show {
		return
	}
	b := &a.disc
	cur := st.cur
	_, p := curPalette()
	m := L()
	visibleCount, attentionCount, starredCount := st.visibleCount, st.attentionCount, st.starredCount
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
	ui.Box().Key("disc-filter-bar-"+d.key).Style(
		style.Width(style.Fill),
		style.Padding(6, 0),
		style.BorderWidth(0, 0, hairline, 0), style.BorderColor(p.line), style.NoShrink(true),
	).Children(func() {
		a.transcriptColumn(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
				pill("all", m.DiscFilterAll(visibleCount), cur == "", func() { setFilter("") })
				if attentionCount > 0 || cur == "attention" {
					pill("attention", m.DiscFilterAttention(attentionCount), cur == "attention", func() { setFilter("attention") })
				}
				if starredCount > 0 || cur == "starred" {
					pill("starred", m.DiscFilterStarred(starredCount), cur == "starred", func() { setFilter("starred") })
				}
				ui.Spacer()
				if st.larkGroup {
					larkPill := m.DiscLarkSource()
					if st.larkChatName != "" {
						larkPill = st.larkChatName
					}
					ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
						larkIcon(smallIcon()-2, larkPill)
						mutedText(larkPill, style.SingleLine(true))
					})
				}
			})
		})
	})
}

func discTurnShowLarkTag(d *discDetail, fromLark bool) bool {
	if !fromLark {
		return false
	}
	if d != nil && d.info.Lark && (d.info.LarkChatType == "group" || d.info.LarkChatType == "task") {
		return false
	}
	return true
}

func discLarkSourceLabel(m locales.Messages, chatType string) string {
	if chatType == "task" {
		return m.BotsLarkTaskBadge()
	}
	return m.DiscLarkSource()
}

// discTurnShouldShowDivider 判断该回合是否需要在消息上方渲染紧凑状态分隔条：
// 普通已完成、进行中或无执行状态的正常轮次与活跃会话/方案 A 原型保持一致，省略顶部冗余「#N 时间 [已完成 · Xs]」条；
// 仅在待处理（wait）、失败（fail）、关键星标（Starred）或手动展开的静默跳过（silent）轮次保留紧凑状态条。
func discTurnShouldShowDivider(t discTurnSummary) bool {
	if t.Starred {
		return true
	}
	switch t.StatusKind {
	case "wait", "fail", "silent":
		return true
	default:
		return false
	}
}

// discTurnDividerRowLive 渲染异常/关键/展开静默回合顶部的紧凑 1px 状态分隔条。
func (a *app) discTurnDividerRowLive(d *discDetail, t discTurnSummary, turnIndexOf func(string) int) {
	if !discTurnShouldShowDivider(t) {
		return
	}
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
		style.Width(style.Fill),
		style.Padding(4, 0),
		style.Gap(8), style.Align(style.Center),
	).Children(func() {
		ui.Box().Style(style.Width(14), style.Height(hairline), style.Background(lineColor), style.NoShrink(true))
		if turnIndexOf != nil {
			turnKey := t.Key
			fallbackIdx := t.Index
			ui.Text(func() string {
				idx := fallbackIdx
				if cur := turnIndexOf(turnKey); cur > 0 {
					idx = cur
				}
				return m.DiscTurnIndex(idx)
			}).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.Font(monoFont), style.FontFeatures("tnum"), style.NoShrink(true))
		} else {
			smallText(m.DiscTurnIndex(t.Index), p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.NoShrink(true))
		}
		if discTurnShowLarkTag(d, t.FromLark) {
			chatType := ""
			if d != nil {
				chatType = d.info.LarkChatType
			}
			discTag(discLarkSourceLabel(m, chatType), soft(th, p.sky), p.sky, style.NoShrink(true))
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
			if t.ActiveExec != nil && execDurationRunning(*t.ActiveExec) {
				ui.Row().Key("tdiv-live-"+t.ActiveExec.ID).Style(
					style.Padding(2, 6), style.Radius(rSmall), style.Background(bg),
					style.Align(style.Center), style.NoShrink(true),
				).Children(func() {
					smallText(t.StatusText+" · ", fg, style.SingleLine(true), style.NoShrink(true))
					execDurationView(*t.ActiveExec, style.FontSize(fsSmall), style.TextColor(fg), style.FontFeatures("tnum"), style.SingleLine(true))
				})
			} else {
				badge := t.StatusText
				if t.Duration != "" {
					badge += " · " + t.Duration
				}
				discTag(badge, bg, fg, style.FontFeatures("tnum"), style.NoShrink(true))
			}
		}
		ui.Box().Style(style.Grow(1), style.Height(hairline), style.Background(lineColor))
	})
}

// discChatterGroupRow 渲染飞书群旁听同步折叠胶囊（对齐 760pt 版心，默认靠右收起，点击展开/收起连续同事讨论）。
func (a *app) discChatterGroupRow(grp discChatterGroup) {
	th, p := curPalette()
	m := L()
	b := &a.disc
	open := b.chatterExpanded[grp.ID]
	a.transcriptColumn(func() {
		ui.Row().Key(grp.ID).Style(style.Width(style.Fill), style.Padding(2, 0), style.Justify(style.End)).Children(func() {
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
				if b.chatterExpanded[grp.ID] {
					delete(b.chatterExpanded, grp.ID)
				} else {
					if b.chatterExpanded == nil {
						b.chatterExpanded = map[string]bool{}
					}
					b.chatterExpanded[grp.ID] = true
				}
				b.uiRev++
				a.markDiscDirty()
			})
		})
	})
}

// discSilentGroupRow 渲染以 NO_REPLY 静默跳过的飞书回合折叠胶囊（对齐 760pt 版心，默认靠右收起，点击展开/收起原消息）。
func (a *app) discSilentGroupRow(grp discSilentGroup) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	open := b.chatterExpanded[grp.ID]
	a.transcriptColumn(func() {
		ui.Row().Key(grp.ID).Style(style.Width(style.Fill), style.Padding(2, 0), style.Justify(style.End)).Children(func() {
			pill := ui.Row().Style(
				style.Gap(6), style.Padding(4, 12), style.Radius(full(sz(24))),
				style.Background(p.card), style.BorderWidth(hairline), style.BorderColor(p.line),
				style.Hover(style.Background(p.wash)), hoverColorTransition, style.Align(style.Center),
			).Role(ui.RoleButton).Label(m.DiscSilentSkipped(len(grp.Turns)))
			pressable(pill)
			pill.Children(func() {
				larkIcon(smallIcon()-2, m.DiscLarkSource())
				smallText(m.DiscSilentSkipped(len(grp.Turns)), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.NoShrink(true))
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
				if b.chatterExpanded[grp.ID] {
					delete(b.chatterExpanded, grp.ID)
				} else {
					if b.chatterExpanded == nil {
						b.chatterExpanded = map[string]bool{}
					}
					b.chatterExpanded[grp.ID] = true
				}
				b.uiRev++
				a.markDiscDirty()
			})
		})
	})
}

// discExecHasStepOrTrace 报告进行中执行是否已有首个工具调用、子代理、过程事件、流式草稿、已决审批或终端等待提示：
// 尚未产出步骤前展示无边框共享原语 chatInlineWorkingStrip，首个步骤/trace 出现后平稳交棒给结构化执行卡。
func discExecHasStepOrTrace(d *discDetail, x discExec, b *discBoard) bool {
	if x.TraceCount > 0 || d.isExecLiveWaiting(x) {
		return true
	}
	if pr, ok := d.progress[x.ID]; ok {
		if pr.Tool != "" || pr.Subagents > 0 || strings.TrimSpace(pr.Draft) != "" {
			return true
		}
	}
	if b != nil {
		if tr, ok := b.traceData[x.ID]; ok && tr.EventCount > 0 {
			return true
		}
	}
	if len(discExecResolvedPerms(d.resolvedPerms, x)) > 0 {
		return true
	}
	return false
}

// discAgentExecRow 在 760pt 居中版心内渲染未定稿/异常执行：
//   - 单条纯运行态（尚未产出首个步骤/trace）：挂起权限审批卡时自动隐藏，否则复用共享原语 chatInlineWorkingStrip；
//   - 首个步骤/trace 出现、多成员并行或进入 held/blocked/queued/failed/stopped/liveWaiting 态时平稳交棒给 execCard。
func (a *app) discAgentExecRow(d *discDetail, msg discMessage, xs []discExec) {
	if len(xs) == 0 {
		return
	}
	c := ui.Current()
	t := currentTheme(c)
	rm := reduceMotion(c)
	m := L()
	isDirect1on1 := a.discIsDirect1on1(d)

	if len(xs) == 1 {
		x := xs[0]
		if (x.State == "starting" || x.State == "running") && !discExecHasStepOrTrace(d, x, &a.disc) {
			// 挂起权限审批卡时自动隐藏行内「正在处理」条（对齐 session_chat_overlays.go）。
			if len(d.permsForExec(x.ID)) > 0 || (d.writable() && len(d.perms) > 0) {
				return
			}
			ds := a.discDockFor(d.key)
			execID := x.ID
			a.transcriptColumn(func() {
				chatInlineWorkingStrip(chatInlineWorkingConfig{
					Key:          "disc-inline-working-" + execID,
					Status:       agent.StatusWorking,
					Stopping:     ds != nil && ds.stopping,
					Theme:        t,
					ReduceMotion: rm,
					Msg:          &m,
					StatusLine: func() string {
						a.sigs.discSig().Get()
						pr, ok := d.progress[execID]
						if !ok {
							return ""
						}
						ph := strings.TrimSpace(pr.Phase)
						if ph == "" || strings.EqualFold(ph, "running") || strings.EqualFold(ph, "starting") {
							return ""
						}
						return ph
					},
				})
			})
			return
		}
	}

	first := xs[0]
	mem := d.member(first.Member)
	roleID, agName, memName := "", first.Agent, ""
	if mem != nil {
		roleID = mem.BotID
		agName = cmp.Or(mem.Agent, agName)
		memName = strings.TrimSpace(mem.Name)
	}
	multi := len(xs) > 1
	a.transcriptColumn(func() {
		ui.Column().Key("execleft-"+msg.ID).Style(
			style.Width(style.Fill), style.Gap(6), style.Padding(4, 0), style.MinWidth(0),
		).Children(func() {
			if !isDirect1on1 && !multi && memName != "" {
				a.ensureRolesLoaded()
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					a.memberRoleAvatar(roleID, agName, discMsgAvatarSize())
					smallText(memName, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
				})
			}
			for _, x := range xs {
				a.execCard(d, x, multi)
			}
		})
	})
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
		var setOut struct {
			Content string `json:"content"`
		}
		// 直接调用服务端带锁且去重的 append 模式，避免客户端先读后写吞错导致整篇覆盖历史记忆。
		err := client.Call(ctx, "bot.memory.set", map[string]any{
			"id":      botID,
			"mode":    "append",
			"content": note,
		}, &setOut)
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
			if !archived {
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
					a.discMarkdownView(d, discMessage{}, fsSmall, 0, nil).page(parseMarkdown(strings.TrimSpace(st.memory)))
				})
			}
			ui.Row().Style(style.Justify(style.End)).Children(func() {
				pressable(compactButton(m.DiscMemoryEditFull()).Key("mem-edit-full")).OnClick(func() {
					a.openRolesWindowToRole(botID)
				})
			})
		})

		hline()
		ui.Column().Key("bot-ins-soul-" + botID).Style(style.Gap(6)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				cardTitle(m.DiscSoulTitle()).Style(style.Grow(1))
				pressable(iconButtonSized(iconPencil, m.DiscMemoryEditFull(), compactBox(), smallIcon())).OnClick(func() {
					a.openRolesWindowToRole(botID)
				})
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
					if !archived {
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

	silentCount := 0
	for _, t := range turns {
		if t.Silent {
			silentCount++
		}
	}
	showSilent := b.showSilentTurns[d.key]
	visibleTurns := make([]discTurnSummary, 0, len(turns))
	for _, t := range turns {
		if t.Silent && !showSilent {
			continue
		}
		visibleTurns = append(visibleTurns, t)
	}
	ui.Column().Key("bot-ins-turns-" + d.key).Style(style.Gap(8)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			cardTitle(m.DiscTurnsTitle()).Style(style.Grow(1))
			if silentCount > 0 {
				lbl := m.DiscTurnsShowSilent(silentCount)
				if showSilent {
					lbl = m.DiscTurnsHideSilent()
				}
				toggle := ui.Row().Key("turns-silent-toggle-"+d.key).Style(
					style.Padding(2, 6), style.Radius(rRow),
					style.Background(style.Transparent), style.Hover(style.Background(p.wash)),
					hoverColorTransition, style.Align(style.Center), style.NoShrink(true),
				).Role(ui.RoleButton).Label(lbl)
				pressable(toggle)
				toggle.Children(func() {
					mutedText(lbl, style.FontFeatures("tnum"), style.SingleLine(true))
				})
				toggle.OnClick(func() {
					if b.showSilentTurns == nil {
						b.showSilentTurns = map[string]bool{}
					}
					if showSilent {
						delete(b.showSilentTurns, d.key)
					} else {
						b.showSilentTurns[d.key] = true
					}
					b.uiRev++
					a.markDiscDirty()
				})
			}
			smallText(fmt.Sprint(len(visibleTurns)), p.faint, style.FontFeatures("tnum"))
		})
		if len(visibleTurns) == 0 {
			mutedText(m.DiscTurnsEmpty(), style.LineHeight(1.45))
		} else {
			for i := len(visibleTurns) - 1; i >= 0; i-- {
				t := visibleTurns[i]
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
				case "silent":
					stCol = p.faint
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
						if discTurnShowLarkTag(d, t.FromLark) {
							discTag(discLarkSourceLabel(m, d.info.LarkChatType), soft(th, p.sky), p.sky)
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
