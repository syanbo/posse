// Package nativechat 抽离原生会话（Claude / Codex / Antigravity / Grok）的
// 屏幕实时草稿提取（Drafter）与原生会话日志本轮回复读取，供桌面机器人会话、移动端原生聊天与飞书网关共用。
package nativechat

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/history"
)

// 草稿是 agent 正在写、会话文件里还没有的那段回复，从终端屏幕上取（posse.draft.v1）。
// Claude 的正文一块写完才进会话文件，Codex 要等一轮结束，界面不看屏幕就要干等。
//
// 屏幕上是 TUI 排过版的文字：按终端宽度折行、续行缩进 2 格，Markdown 符号被吃掉或换了样子，
// 所以草稿只当纯文本，正式消息到了由界面换掉。

var (
	// Codex 的工具条目："• Ran ls"、"• Explored"（新版 codex-cli 0.180+ 也用 "▸ Ran sleep 3" / "▾ Explored"），下面跟 "  └ …"
	codexToolRe = regexp.MustCompile(`^[•▸▾] (Working|Waiting|Running|Ran|Explored|Exploring|Edited|Editing|Called|Calling|Searched|Searching|Updated Plan|Applied|Added|Deleted)\b`)
	// Claude 的工具调用开头："⏺ Bash(ls)"
	claudeToolRe = regexp.MustCompile(`^⏺ [A-Z][\w-]*\(`)
	// Codex 一轮结束后接在回复下面的 "  Worked for 1m 33s • 02:02"，有的版本是 "─ Worked for … ─"
	codexWorkedRe = regexp.MustCompile(`^[\s─]*Worked for \d`)
	listItemRe    = regexp.MustCompile(`^([-*•◦]|\d+[.)]) `)
)

const draftHold = 4
const draftMutable = 6

// Drafter 从终端屏幕提取尚未落盘的流式草稿，并自动剔除已写入原生日志的正文。
type Drafter struct {
	agent  string
	rows   []string
	head   string
	known  string
	prompt string
	sent   string
	last   string
	held   int
}

// NewDrafter 为支持屏幕草稿提取的引擎创建 Drafter；不支持时返回 nil。
func NewDrafter(agentName string) *Drafter {
	if agentName != "claude" && agentName != "codex" && agentName != "antigravity" {
		return nil
	}
	return &Drafter{agent: agentName}
}

// Current 返回最近一次算出的流式草稿正文。
func (d *Drafter) Current() string {
	if d == nil {
		return ""
	}
	return d.sent
}

// Note 记下会话文件里新出现的助手正文：屏幕上同一段之后不再当草稿。
func (d *Drafter) Note(msgs []history.ChatMessage) {
	if d == nil {
		return
	}
	if d.agent == "antigravity" {
		for _, msg := range msgs {
			switch msg.Role {
			case "user":
				d.prompt, d.known = antigravityPromptNorm(MessageText(msg)), ""
				d.rows, d.head = nil, ""
			case "assistant":
				if t := antigravityDraftNorm(MessageText(msg), false); t != "" {
					d.known = t
				}
			}
		}
		return
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			if t := DraftNorm(MessageText(msgs[i])); t != "" {
				d.known = t
				return
			}
		}
	}
}

// NotePrompt 直接记录本轮用户发送的原文（供 Antigravity 识别屏幕提示结束位置）。
func (d *Drafter) NotePrompt(prompt string) {
	if d == nil || d.agent != "antigravity" {
		return
	}
	if p := antigravityPromptNorm(prompt); p != "" {
		d.prompt = p
	}
}

// MessageText 返回单条原生日志消息拼接后的纯文本正文。
func MessageText(msg history.ChatMessage) string {
	var b strings.Builder
	for _, blk := range msg.Blocks {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
		}
	}
	return b.String()
}

// Next 用这一帧屏幕算出草稿。working 表示 agent 正在干活；changed 为 false 表示和上次推的一样。
func (d *Drafter) Next(screen []string, cols int, working bool) (text string, changed bool) {
	if d == nil {
		return "", false
	}
	if !working {
		d.rows, d.head = nil, ""
		return d.emit("")
	}
	prev, head := d.rows, d.head
	var body []string
	var start, ok bool
	if d.agent == "antigravity" {
		body, start, ok = antigravityReplyBlock(screen, d.prompt, len(prev) != 0)
	} else {
		body, start, ok = replyBlock(d.agent, screen)
	}
	same := false
	switch {
	case !ok:
		d.rows, d.head = nil, ""
	case start:
		same = head != "" && (strings.HasPrefix(body[0], head) || strings.HasPrefix(head, body[0]))
		d.rows, d.head = body, body[0]
	case len(d.rows) == 0:
		d.rows = body
	default:
		same = true
		d.rows = stitch(d.rows, body)
	}
	text = draftText(d.rows, cols)
	n := DraftNorm(text)
	logged := n
	if d.agent == "antigravity" && d.known != "" {
		logged = antigravityDraftNorm(text, true)
	}
	if n == "" || logged != "" && strings.Contains(d.known, logged) {
		text = ""
	}
	if old := DraftNorm(d.sent); same && text != "" && old != "" && !strings.HasPrefix(n, old) && d.held < draftHold {
		d.held++
		d.rows, d.head = prev, head
		return d.sent, false
	}
	d.held = 0
	return d.emit(text)
}

func (d *Drafter) emit(text string) (string, bool) {
	if text == d.sent {
		return text, false
	}
	d.last, d.sent = d.sent, text
	return text, true
}

// Frame 返回增量或全量草稿帧（供移动端流式协议推送）。
func (d *Drafter) Frame(text string) map[string]any {
	if d.last != "" && len(text) > len(d.last) && strings.HasPrefix(text, d.last) {
		return map[string]any{"type": "draft", "append": text[len(d.last):]}
	}
	return map[string]any{"type": "draft", "text": text}
}

func replyBlock(agentName string, screen []string) (body []string, start, ok bool) {
	end := inputTop(agentName, screen)
	top := 0
	if agentName == "codex" && end > 0 && strings.HasPrefix(screen[0], "› ") && strings.HasSuffix(screen[0], "…") {
		top = 1
	}
	head := -1
	for i := end - 1; i >= top; i-- {
		line := screen[i]
		if line == "" || line[0] == ' ' {
			continue
		}
		if agent.ParseStatusLine([]string{line}) != "" {
			end = i
			continue
		}
		head = i
		break
	}
	rows := screen[max(head, top):end]
	from := 0
	if head >= 0 {
		h := rows[0]
		switch agentName {
		case "claude":
			if !strings.HasPrefix(h, "⏺ ") || claudeToolRe.MatchString(h) {
				return nil, false, false
			}
		case "codex":
			if !strings.HasPrefix(h, "• ") || codexToolRe.MatchString(h) {
				return nil, false, false
			}
		}
		_, first, _ := strings.Cut(h, " ")
		body, from = []string{first}, 1
	}
	for i := from; i < len(rows); i++ {
		t := strings.TrimLeft(rows[i], " ")
		if agentName == "claude" && strings.HasPrefix(t, "⎿") {
			return nil, false, false
		}
		if agentName == "codex" && (strings.HasPrefix(t, "└") || strings.HasPrefix(t, "▸ ") || strings.HasPrefix(t, "▾ ") || codexWorkedRe.MatchString(rows[i])) {
			rows = rows[:i]
			break
		}
	}
	body = append(body, dedent(rows[from:])...)
	filled := nonEmpty(body)
	if len(filled) == 0 {
		return nil, false, false
	}
	if agentName == "claude" && head >= 0 && len(filled) == 1 && strings.HasSuffix(body[0], "…") {
		return nil, false, false
	}
	return body, head >= 0, true
}

// InputReady 判断终端屏幕是否已画出目标 CLI 的交互输入框，用于 --resume 懒恢复
// 在无 SessionStart Hook（如 Codex / Antigravity）时确认 TUI 已就绪可接收输入。
func InputReady(agentName string, screen []string) bool {
	switch agentName {
	case "claude", "codex":
		top := inputTop(agentName, screen)
		return top >= 0 && top < len(screen)
	case "antigravity":
		return antigravityInputTop(screen) >= 0
	default:
		return false
	}
}

// IdleEmptyInput 严格判断屏幕是否处于「无运行/忙碌状态行 + 底部存在空输入提示符」，
// 避免在模型思考或执行工具期间底部输入框常驻屏幕时被误判为回合空闲。
func IdleEmptyInput(agentName string, screen []string) bool {
	if !InputReady(agentName, screen) {
		return false
	}
	switch agentName {
	case "antigravity":
		return agent.AntigravityIdleEmptyPrompt(screen)
	case "claude":
		if agent.ParseStatusLine(screen) != "" {
			return false
		}
		top := inputTop("claude", screen)
		if top < 0 || top+1 >= len(screen) {
			return false
		}
		bottom := len(screen)
		for i := top + 2; i < len(screen); i++ {
			if isRuleLine(screen[i]) {
				bottom = i
				break
			}
		}
		if hasExternalBusyHint(screen, top+1, bottom) {
			return false
		}
		var lines []string
		lines = append(lines, strings.TrimSpace(strings.TrimPrefix(screen[top+1], "❯")))
		for i := top + 2; i < bottom; i++ {
			lines = append(lines, strings.TrimSpace(screen[i]))
		}
		text := strings.TrimSpace(strings.Join(lines, "\n"))
		return text == "" || isClaudePlaceholder(text)
	case "codex":
		if agent.ParseStatusLine(screen) != "" {
			return false
		}
		last := lastNonEmptyIndex(screen)
		top := inputTop("codex", screen)
		if top < 0 || top > last || last-top > maxCodexInputTailGap {
			return false
		}
		first := strings.TrimSpace(strings.TrimPrefix(screen[top], "›"))
		if first != "" && !isCodexPlaceholder(first) {
			return false
		}
		for i := top + 1; i <= last; i++ {
			raw := screen[i]
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			if isExternalBusyLine(raw) || isCodexOutputLine(raw, trimmed) {
				return false
			}
			if !isCodexIdleFooter(trimmed) {
				return false
			}
		}
		if hasExternalBusyHint(screen, top, top+1) {
			return false
		}
		return true
	default:
		return false
	}
}

// SupportsPendingInput 报告目标 Agent 是否具备可核验的底部输入框屏幕解析能力。
func SupportsPendingInput(agentName string) bool {
	switch agent.NormalizeName(agentName) {
	case "claude", "codex", "antigravity":
		return true
	default:
		return false
	}
}

// PendingSubmittedInput 严格判断目标 CLI（claude / codex / antigravity）底部输入框是否仍残留本次已注入但未提交的文本。
// 任一前置条件不满足、屏幕忙碌、输入框为空、显示无关草稿，或 Agent 不受支持时，均 fail-closed 返回 false。
func PendingSubmittedInput(agentName string, screen []string, sentText string) bool {
	name := agent.NormalizeName(agentName)
	if !SupportsPendingInput(name) || strings.TrimSpace(sentText) == "" {
		return false
	}
	if !InputReady(name, screen) || agent.ParseStatusLine(screen) != "" || IdleEmptyInput(name, screen) {
		return false
	}
	if name == "antigravity" && antigravityBusyOnScreen(screen) {
		return false
	}
	inputText, ok := currentInputText(name, screen)
	if !ok {
		return false
	}
	return inputMatchesSent(inputText, sentText)
}

func currentInputText(agentName string, screen []string) (string, bool) {
	switch agentName {
	case "claude":
		return claudeInputText(screen)
	case "codex":
		return codexInputText(screen)
	case "antigravity":
		return antigravityInputText(screen)
	default:
		return "", false
	}
}

// maxCodexInputTailGap 限制 Codex 底部输入框首行距屏幕最后一个非空行的最大行数，避免误命中上方历史对话中的 `› ` 行。
const maxCodexInputTailGap = 12

var cliExternalBusyHints = []string{
	"esc to interrupt",
	"tab to queue",
	"esc to cancel",
	"ctrl+c to stop",
	"ctrl+c to cancel",
	"do you want to proceed",
	"enter to confirm",
	"enter to select",
	"y to confirm",
	"waiting for decision",
	"approve plan?",
	"trust this workspace",
	"do you trust",
}

func lastNonEmptyIndex(screen []string) int {
	for i := len(screen) - 1; i >= 0; i-- {
		if strings.TrimSpace(screen[i]) != "" {
			return i
		}
	}
	return -1
}

// hasExternalBusyHint 检查输入框上下邻近区域是否存在忙碌或交互确认提示，跳过输入框内部正文行本身。
func hasExternalBusyHint(screen []string, bodyStart, bodyEnd int) bool {
	last := lastNonEmptyIndex(screen)
	if last < 0 {
		return false
	}
	start := max(last-14, 0)
	if bodyStart >= 0 {
		start = min(start, max(bodyStart-4, 0))
	}
	for i := last; i >= start; i-- {
		if i >= bodyStart && i < bodyEnd {
			continue
		}
		if isExternalBusyLine(screen[i]) {
			return true
		}
	}
	return false
}

func isExternalBusyLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, hint := range cliExternalBusyHints {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

func isClaudePlaceholder(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, `Try "`) && strings.HasSuffix(t, `"`) && !strings.Contains(t, "\n")
}

func isCodexPlaceholder(text string) bool {
	return strings.EqualFold(strings.TrimSpace(text), "Ask Codex to do anything")
}

func claudeInputText(screen []string) (string, bool) {
	top := inputTop("claude", screen)
	if top < 0 || top+1 >= len(screen) {
		return "", false
	}
	// 要求底部输入框存在完整闭合的下边框横线，避免残缺过渡帧或非输入框区域误判。
	bottom := -1
	for i := top + 2; i < len(screen); i++ {
		if isRuleLine(screen[i]) {
			bottom = i
			break
		}
	}
	if bottom <= top+1 {
		return "", false
	}
	if hasExternalBusyHint(screen, top+1, bottom) {
		return "", false
	}
	var lines []string
	first := strings.TrimSpace(strings.TrimPrefix(screen[top+1], "❯"))
	lines = append(lines, first)
	for i := top + 2; i < bottom; i++ {
		lines = append(lines, strings.TrimSpace(screen[i]))
	}
	text := strings.TrimSpace(strings.Join(lines, "\n"))
	if text == "" || isClaudePlaceholder(text) {
		return "", false
	}
	return text, true
}

func codexInputText(screen []string) (string, bool) {
	last := lastNonEmptyIndex(screen)
	top := inputTop("codex", screen)
	if top < 0 || top > last || last-top > maxCodexInputTailGap {
		return "", false
	}
	first := strings.TrimSpace(strings.TrimPrefix(screen[top], "›"))
	if first == "" || isCodexPlaceholder(first) {
		return "", false
	}
	isSlash := strings.HasPrefix(first, "/")
	lines := []string{first}
	bodyEnd := top + 1
	inBody := true
	inSlashMenu := false
	for i := top + 1; i <= last; i++ {
		raw := screen[i]
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			inBody = false
			continue
		}
		if isExternalBusyLine(raw) {
			return "", false
		}
		if isCodexIdleFooter(trimmed) {
			inBody = false
			inSlashMenu = false
			continue
		}
		if isCodexOutputLine(raw, trimmed) {
			return "", false
		}
		if isSlash && strings.HasPrefix(trimmed, "/") {
			// 单行斜杠命令下方紧贴的候选补全项跳过不拼入输入框正文。
			inBody = false
			inSlashMenu = true
			continue
		}
		if inBody && strings.HasPrefix(raw, "  ") && !isRuleLine(raw) {
			lines = append(lines, trimmed)
			bodyEnd = i + 1
			continue
		}
		if inSlashMenu && strings.HasPrefix(raw, "  ") && !isRuleLine(raw) {
			continue
		}
		// 下方出现任何非空非空闲页脚行，说明该 `› ` 位于历史对话区而非当前底部输入框。
		return "", false
	}
	if hasExternalBusyHint(screen, top, bodyEnd) {
		return "", false
	}
	text := strings.TrimSpace(strings.Join(lines, "\n"))
	if text == "" || isCodexPlaceholder(text) {
		return "", false
	}
	return text, true
}

func isRuleLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return trimmed != "" && strings.Trim(trimmed, "─━") == ""
}

func isCodexIdleFooter(trimmed string) bool {
	lower := strings.ToLower(trimmed)
	return strings.Contains(lower, "for shortcuts") ||
		strings.Contains(lower, "context ") ||
		strings.Contains(lower, "% left") ||
		strings.Contains(lower, "% used") ||
		strings.Contains(lower, "window") ||
		strings.Contains(trimmed, "⚠")
}

func isCodexOutputLine(raw, trimmed string) bool {
	return strings.HasPrefix(trimmed, "• ") ||
		strings.HasPrefix(trimmed, "◦ ") ||
		strings.HasPrefix(trimmed, "▸ ") ||
		strings.HasPrefix(trimmed, "▾ ") ||
		strings.HasPrefix(trimmed, "└") ||
		codexWorkedRe.MatchString(raw) ||
		boxRow(raw)
}

// minPendingPrefixRunes 是窄屏截断前缀/后缀匹配所需的最小非空字符数，避免短草稿巧合命中长指令。
const minPendingPrefixRunes = 12

func inputMatchesSent(inputText, sentText string) bool {
	inNorm := normalizeSpaces(inputText)
	sentFull := normalizeSpaces(sentText)
	sentFirst := normalizeSpaces(firstNonEmptyLine(sentText))
	if inNorm == "" || sentFull == "" || sentFirst == "" {
		return false
	}
	if inNorm == sentFull || inNorm == sentFirst {
		return true
	}
	hasLeadingEllipsis := strings.HasPrefix(inNorm, "…") || strings.HasPrefix(inNorm, "...")
	hasTrailingEllipsis := strings.HasSuffix(inNorm, "…") || strings.HasSuffix(inNorm, "...")
	inCore := trimEllipsis(inNorm)
	inCompact := compactSpaces(inCore)
	sentFullCompact := compactSpaces(sentFull)
	sentFirstCompact := compactSpaces(sentFirst)
	if inCompact == "" {
		return false
	}
	if !hasLeadingEllipsis && !hasTrailingEllipsis {
		if inCompact == sentFullCompact || inCompact == sentFirstCompact {
			return true
		}
		if strings.HasPrefix(sentFullCompact, inCompact) && strings.HasPrefix(inCompact, sentFirstCompact) {
			return true
		}
	}
	if !hasLeadingEllipsis && hasTrailingEllipsis && utf8.RuneCountInString(inCompact) >= minPendingPrefixRunes {
		if strings.HasPrefix(sentFullCompact, inCompact) || strings.HasPrefix(sentFirstCompact, inCompact) {
			return true
		}
	}
	if hasLeadingEllipsis && !hasTrailingEllipsis && utf8.RuneCountInString(inCompact) >= minPendingPrefixRunes {
		if strings.HasSuffix(sentFullCompact, inCompact) || strings.HasSuffix(sentFirstCompact, inCompact) {
			return true
		}
	}
	return false
}

func normalizeSpaces(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func compactSpaces(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

func firstNonEmptyLine(s string) string {
	for line := range strings.Lines(s) {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

func trimEllipsis(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "...")
	s = strings.TrimPrefix(s, "…")
	s = strings.TrimSuffix(s, "...")
	s = strings.TrimSuffix(s, "…")
	return strings.TrimSpace(s)
}

func inputTop(agentName string, screen []string) int {
	for i := len(screen) - 1; i > 0; i-- {
		switch agentName {
		case "claude":
			if strings.HasPrefix(screen[i], "❯") && strings.HasPrefix(screen[i-1], "─") {
				return i - 1
			}
		case "codex":
			if strings.HasPrefix(screen[i], "› ") || screen[i] == "›" {
				return i
			}
		}
	}
	return len(screen)
}

func dedent(rows []string) []string {
	out := make([]string, len(rows))
	for i, l := range rows {
		n := 0
		for n < 2 && n < len(l) && l[n] == ' ' {
			n++
		}
		out[i] = l[n:]
	}
	return out
}

func stitch(acc, body []string) []string {
	first := -1
	for i, l := range body {
		if strings.TrimSpace(l) != "" {
			first = i
			break
		}
	}
	if first < 0 {
		return acc
	}
	body = body[first:]
	filled := nonEmpty(acc)
	for k := len(filled) - 1; k >= 0; k-- {
		p := filled[k]
		if !sameRow(acc[p], body[0], k == len(filled)-1) {
			continue
		}
		if !follows(acc, filled[k+1:], body[1:], len(filled)-draftMutable) {
			continue
		}
		return append(acc[:p:p], body...)
	}
	return append(append(acc[:len(acc):len(acc)], "", "⋯", ""), body...)
}

func follows(acc []string, rest []int, body []string, loose int) bool {
	j := 0
	for n, p := range rest {
		for j < len(body) && strings.TrimSpace(body[j]) == "" {
			j++
		}
		if j == len(body) {
			return true
		}
		if !sameRow(acc[p], body[j], n == len(rest)-1) && p < loose {
			return false
		}
		j++
	}
	return true
}

func sameRow(old, now string, last bool) bool {
	if old == now {
		return true
	}
	return last && strings.HasPrefix(now, old)
}

func nonEmpty(rows []string) []int {
	var out []int
	for i, l := range rows {
		if strings.TrimSpace(l) != "" {
			out = append(out, i)
		}
	}
	return out
}

func draftText(rows []string, cols int) string {
	avail := cols - 2
	var b strings.Builder
	prev, blank := "", false
	for _, row := range rows {
		if strings.TrimSpace(row) == "" {
			blank = prev != ""
			prev = ""
			continue
		}
		switch {
		case prev != "" && !boxRow(prev) && !boxRow(row) && wrapped(prev, row, avail):
			row = strings.TrimLeft(row, " ")
			if !tight(lastRune(prev)) || !tight(firstRune(row)) {
				b.WriteByte(' ')
			}
		case b.Len() > 0 && blank:
			b.WriteString("\n\n")
		case b.Len() > 0:
			b.WriteByte('\n')
		}
		b.WriteString(row)
		prev, blank = row, false
	}
	return b.String()
}

func wrapped(prev, next string, avail int) bool {
	next = strings.TrimLeft(next, " ")
	if listItemRe.MatchString(next) {
		return false
	}
	word, _, _ := strings.Cut(next, " ")
	return textWidth(prev)+1+textWidth(word) > avail
}

func boxRow(s string) bool {
	return strings.ContainsAny(s, "│┌┐└┘├┤┬┴┼━─")
}

func tight(r rune) bool {
	return wide(r) || strings.ContainsRune("“”‘’…—", r)
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	r := []rune(s)
	if len(r) == 0 {
		return 0
	}
	return r[len(r)-1]
}

func textWidth(s string) int {
	n := 0
	for _, r := range s {
		if wide(r) {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func wide(r rune) bool {
	switch {
	case r < 0x1100:
		return false
	case r <= 0x115F, r >= 0x2E80 && r <= 0xA4CF, r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF, r >= 0xFE30 && r <= 0xFE4F, r >= 0xFF00 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6, r >= 0x1F300 && r <= 0x1F64F, r >= 0x1F900 && r <= 0x1F9FF,
		r >= 0x20000 && r <= 0x3FFFD:
		return true
	}
	return false
}

// DraftNorm 只留字母和数字，用于比对屏幕草稿与原生会话日志里的正式回复是否重复。
func DraftNorm(s string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		for _, r := range line {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				b.WriteRune(unicode.ToLower(r))
			}
		}
	}
	return b.String()
}
