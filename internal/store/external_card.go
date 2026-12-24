package store

import (
	"html"
	"net/url"
	"regexp"
	"strings"
)

// ExternalCardTextSnapshotDegradeNote 是纯文本快照降级提示原文（对应 errtext 中文译文）。
const ExternalCardTextSnapshotDegradeNote = "Rendered from Feishu text snapshot; interactive layout unavailable."

const (
	maxNormalizedCardTitle = 200
	maxNormalizedCardBody  = 4000
	maxNormalizedCardLinks = 12
)

var (
	// 匹配 lark-cli 渲染出的 @姓名(ou_xxxx) 提及，去掉暴露给读者的内部 OpenID 噪音。
	reCardMentionOpenID = regexp.MustCompile(`@([^()\n\r<>]+?)\(ou_[a-zA-Z0-9]+\)`)
)

// NormalizeExternalCard 对历史已入库的 <card ...> 预渲染纯文本快照做幂等结构化还原，
// 使旧消息在桌面端与移动端无需数据库迁移即可正常展示标题、正文与可点外链。
// 该函数会原地修改传入指针，调用方需独占该 ExternalCard 实例。
func NormalizeExternalCard(card *ExternalCard) {
	if card == nil || card.Title != "" || !isCardMarkupSnapshot(card.Body) {
		return
	}
	rawBody := card.Body
	if strings.TrimSpace(card.Fallback) == "" {
		card.Fallback = trimExtCardRunes(rawBody, maxNormalizedCardBody)
	}
	card.Body = ""
	if !ApplyExternalCardMarkup(card, rawBody) {
		card.Body = rawBody
		return
	}
	if card.DegradeNote != "" {
		card.DegradeNote = stripDegradeNoteSentence(card.DegradeNote, ExternalCardTextSnapshotDegradeNote)
		if card.DegradeNote == "" {
			card.Degraded = false
		}
	}
}

// ApplyExternalCardMarkup 解析 lark-cli 预渲染的 <card title="..." subtitle="...">...</card> 快照，
// 拆出标题、副标题、清洗后的 Markdown 正文及独立按钮外链，不覆盖卡片上已由 JSON 填好的字段。
func ApplyExternalCardMarkup(card *ExternalCard, raw string) bool {
	if card == nil {
		return false
	}
	title, subtitle, body, links, ok := parseCardMarkupSnapshot(raw)
	if !ok {
		return false
	}
	if card.Title == "" && title != "" {
		card.Title = trimExtCardRunes(title, maxNormalizedCardTitle)
	}
	if card.Subtitle == "" && subtitle != "" {
		card.Subtitle = trimExtCardRunes(subtitle, maxNormalizedCardTitle)
	}
	if card.Body == "" && body != "" {
		card.Body = trimExtCardRunes(body, maxNormalizedCardBody)
	}
	if len(links) > 0 {
		seen := make(map[string]bool, len(card.Links))
		for _, lk := range card.Links {
			seen[lk.URL] = true
		}
		for _, lk := range links {
			if seen[lk.URL] || len(card.Links) >= maxNormalizedCardLinks {
				continue
			}
			seen[lk.URL] = true
			card.Links = append(card.Links, lk)
		}
	}
	return true
}

func isCardMarkupSnapshot(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) < 6 || !strings.EqualFold(s[:5], "<card") {
		return false
	}
	ch := s[5]
	return ch == '>' || ch == '/' || ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
}

func parseCardMarkupSnapshot(raw string) (title, subtitle, body string, links []CardLink, ok bool) {
	s := strings.TrimSpace(raw)
	if !isCardMarkupSnapshot(s) {
		return "", "", "", nil, false
	}
	attrStr, bodyStart, selfClosing, found := findCardOpenTagEnd(s)
	if !found {
		return "", "", "", nil, false
	}
	attrs := parseCardTagAttrs(attrStr)
	title = strings.TrimSpace(attrs["title"])
	subtitle = strings.TrimSpace(attrs["subtitle"])

	inner := ""
	if !selfClosing && bodyStart <= len(s) {
		inner = strings.TrimSpace(s[bodyStart:])
		// 兼容结尾闭合标签，以及因 4000 字符截断留在末尾的半截闭合标签（如 "</ca…"）
		inner = stripCardCloseTagTail(inner)
	}

	body, links = cleanCardMarkupBody(inner)
	if title == "" && subtitle == "" && body == "" && len(links) == 0 {
		return "", "", "", nil, false
	}
	return title, subtitle, body, links, true
}

// findCardOpenTagEnd 扫描 <card ...> 开标签，忽略属性引号内部的 '>'。
func findCardOpenTagEnd(s string) (attrStr string, bodyStart int, selfClosing bool, ok bool) {
	var quote byte
	escaped := false
	for i := 5; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote && isCardAttrQuoteEnd(s, i+1) {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			rawAttrs := s[5:i]
			trimmed := strings.TrimRight(rawAttrs, " \t\r\n")
			if strings.HasSuffix(trimmed, "/") {
				selfClosing = true
				rawAttrs = strings.TrimSuffix(trimmed, "/")
			}
			return strings.TrimSpace(rawAttrs), i + 1, selfClosing, true
		}
	}
	return "", 0, false, false
}

// isCardAttrQuoteEnd 判断引号位置是否真的是属性结束（容忍标题里未转义的裸引号）。
func isCardAttrQuoteEnd(s string, next int) bool {
	j := next
	for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n') {
		j++
	}
	if j >= len(s) {
		return true
	}
	if s[j] == '>' || (s[j] == '/' && j+1 < len(s) && s[j+1] == '>') {
		return true
	}
	// 属性之间必须至少间隔一个空白，防止标题里未转义引号后紧跟 "code=500" 被误判为新属性。
	if j == next {
		return false
	}
	// 若后面紧跟合法的 attr= 形式，则认为当前属性值在此结束
	k := j
	for k < len(s) && ((s[k] >= 'a' && s[k] <= 'z') || (s[k] >= 'A' && s[k] <= 'Z') || (s[k] >= '0' && s[k] <= '9') || s[k] == '_' || s[k] == '-') {
		k++
	}
	return k > j && k < len(s) && s[k] == '='
}

func parseCardTagAttrs(attrStr string) map[string]string {
	attrs := map[string]string{}
	i := 0
	n := len(attrStr)
	for i < n {
		for i < n && (attrStr[i] == ' ' || attrStr[i] == '\t' || attrStr[i] == '\r' || attrStr[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && attrStr[i] != '=' && attrStr[i] != ' ' && attrStr[i] != '\t' && attrStr[i] != '\r' && attrStr[i] != '\n' {
			i++
		}
		key := strings.ToLower(strings.TrimSpace(attrStr[keyStart:i]))
		for i < n && (attrStr[i] == ' ' || attrStr[i] == '\t') {
			i++
		}
		if i >= n || attrStr[i] != '=' {
			continue
		}
		i++
		for i < n && (attrStr[i] == ' ' || attrStr[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		var val string
		if attrStr[i] == '"' || attrStr[i] == '\'' {
			q := attrStr[i]
			i++
			var sb strings.Builder
			escaped := false
			for i < n {
				c := attrStr[i]
				if escaped {
					switch c {
					case '"', '\'', '\\':
						sb.WriteByte(c)
					default:
						sb.WriteByte('\\')
						sb.WriteByte(c)
					}
					escaped = false
					i++
					continue
				}
				if c == '\\' {
					escaped = true
					i++
					continue
				}
				if c == q && isCardAttrQuoteEnd(attrStr, i+1) {
					i++
					break
				}
				sb.WriteByte(c)
				i++
			}
			val = html.UnescapeString(sb.String())
		} else {
			valStart := i
			for i < n && attrStr[i] != ' ' && attrStr[i] != '\t' && attrStr[i] != '\r' && attrStr[i] != '\n' {
				i++
			}
			val = html.UnescapeString(attrStr[valStart:i])
		}
		if key != "" {
			attrs[key] = val
		}
	}
	return attrs
}

type cardBodyToken struct {
	isRule  bool
	isBlank bool
	inFence bool
	text    string
}

func stripCardCloseTagTail(inner string) string {
	inner = strings.TrimSpace(inner)
	if len(inner) >= 7 && strings.EqualFold(inner[len(inner)-7:], "</card>") {
		return strings.TrimSpace(inner[:len(inner)-7])
	}
	// 处理 4000 字符截断留在末尾的半截闭合标签（例如 "</ca…" / "</card…"）
	if strings.HasSuffix(inner, "…") {
		withoutEllipsis := strings.TrimSuffix(inner, "…")
		lower := strings.ToLower(withoutEllipsis)
		for _, frag := range []string{"</card", "</car", "</ca", "</c"} {
			if strings.HasSuffix(lower, frag) {
				return strings.TrimSpace(withoutEllipsis[:len(withoutEllipsis)-len(frag)])
			}
		}
	}
	return inner
}

func parseMarkdownCodeFence(trimmed string) (ch byte, length int, hasInfo bool, ok bool) {
	if len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return 0, 0, false, false
	}
	ch = trimmed[0]
	i := 0
	for i < len(trimmed) && trimmed[i] == ch {
		i++
	}
	if i < 3 {
		return 0, 0, false, false
	}
	rest := strings.TrimSpace(trimmed[i:])
	if ch == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, false, false
	}
	return ch, i, rest != "", true
}

func cleanCardMarkupBody(inner string) (string, []CardLink) {
	if strings.TrimSpace(inner) == "" {
		return "", nil
	}
	rawLines := strings.Split(strings.ReplaceAll(inner, "\r\n", "\n"), "\n")
	tokens := make([]cardBodyToken, 0, len(rawLines))
	var links []CardLink
	seenLink := map[string]bool{}

	inFence := false
	var fenceChar byte
	fenceLen := 0

	for _, rawLine := range rawLines {
		line := strings.TrimRight(rawLine, " \t")
		trimmed := strings.TrimSpace(line)
		if inFence {
			tokens = append(tokens, cardBodyToken{inFence: true, text: line})
			if ch, n, hasInfo, ok := parseMarkdownCodeFence(trimmed); ok && ch == fenceChar && n >= fenceLen && !hasInfo {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if ch, n, _, ok := parseMarkdownCodeFence(trimmed); ok {
			inFence = true
			fenceChar = ch
			fenceLen = n
			tokens = append(tokens, cardBodyToken{inFence: true, text: line})
			continue
		}
		if trimmed == "" {
			tokens = append(tokens, cardBodyToken{isBlank: true})
			continue
		}
		if isCardHorizontalRule(trimmed) {
			tokens = append(tokens, cardBodyToken{isRule: true})
			continue
		}
		// 整行仅由按钮式 Markdown 链接组成时，抽成结构化外链胶囊，避免正文里重复堆裸链接。
		if lineLinks, matched := extractStandaloneButtonLinks(trimmed); matched {
			for _, lk := range lineLinks {
				if seenLink[lk.URL] || len(links) >= maxNormalizedCardLinks {
					continue
				}
				seenLink[lk.URL] = true
				links = append(links, lk)
			}
			continue
		}
		cleaned := reCardMentionOpenID.ReplaceAllString(line, "@$1")
		tokens = append(tokens, cardBodyToken{text: cleaned})
	}

	// 裁剪首尾空行和孤立分隔线，避免抽走按钮行后留下难看的悬空分割线。
	for len(tokens) > 0 && (tokens[0].isBlank || tokens[0].isRule) {
		tokens = tokens[1:]
	}
	for len(tokens) > 0 && (tokens[len(tokens)-1].isBlank || tokens[len(tokens)-1].isRule) {
		tokens = tokens[:len(tokens)-1]
	}

	var b strings.Builder
	prevWasRule := false
	prevWasBlank := false
	for _, tok := range tokens {
		switch {
		case tok.inFence:
			if b.Len() > 0 && !prevWasRule {
				if prevWasBlank {
					b.WriteString("\n\n")
				} else {
					b.WriteByte('\n')
				}
			}
			b.WriteString(tok.text)
			prevWasRule = false
			prevWasBlank = false
		case tok.isBlank:
			if b.Len() > 0 && !prevWasBlank && !prevWasRule {
				prevWasBlank = true
			}
		case tok.isRule:
			if b.Len() == 0 || prevWasRule {
				continue
			}
			// 分隔线前后必须留空行，否则 CommonMark/goldmark 会把上一行文本误判为 Setext H2 大标题。
			b.WriteString("\n\n---\n\n")
			prevWasRule = true
			prevWasBlank = false
		default:
			if b.Len() > 0 && !prevWasRule {
				if prevWasBlank {
					b.WriteString("\n\n")
				} else {
					b.WriteByte('\n')
				}
			}
			b.WriteString(tok.text)
			prevWasRule = false
			prevWasBlank = false
		}
	}
	return strings.TrimSpace(b.String()), links
}

func isCardHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	var marker byte
	count := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if marker == 0 {
			marker = c
		} else if c != marker {
			return false
		}
		count++
	}
	return count >= 3
}

// extractStandaloneButtonLinks 识别整行只由一个或多个 [label](url) 构成的按钮链接行（支持 URL 内平衡括号）。
// 行首和行尾不允许出现 '|' 等分隔符，防止误抽 Markdown 表格行（如 "| [链接](url) |"）。
func extractStandaloneButtonLinks(trimmed string) ([]CardLink, bool) {
	if !strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	var out []CardLink
	i := 0
	n := len(trimmed)
	count := 0
	for i < n {
		if count > 0 {
			for i < n && (trimmed[i] == ' ' || trimmed[i] == '\t') {
				i++
			}
			if i >= n {
				break
			}
			// 仅允许两个链接之间出现分隔符，不允许拖尾孤立分隔符。
			if trimmed[i] == '|' || trimmed[i] == '/' {
				i++
			} else if strings.HasPrefix(trimmed[i:], "·") {
				i += len("·")
			}
			for i < n && (trimmed[i] == ' ' || trimmed[i] == '\t') {
				i++
			}
			if i >= n {
				return nil, false
			}
		}
		if trimmed[i] != '[' {
			return nil, false
		}
		closeBracket := strings.IndexByte(trimmed[i+1:], ']')
		if closeBracket <= 0 {
			return nil, false
		}
		label := strings.TrimSpace(trimmed[i+1 : i+1+closeBracket])
		urlStart := i + 1 + closeBracket + 1
		if urlStart >= n || trimmed[urlStart] != '(' {
			return nil, false
		}
		// 扫描到与开括号匹配的闭合 ')'，兼容 URL 内平衡括号（如 wiki 链接或 javascript:alert(1)）
		depth := 0
		urlEnd := -1
		for j := urlStart; j < n; j++ {
			switch trimmed[j] {
			case ' ', '\t', '\r', '\n':
				return nil, false
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					urlEnd = j
				}
			}
			if urlEnd >= 0 {
				break
			}
		}
		if urlEnd <= urlStart+1 {
			return nil, false
		}
		rawURL := strings.TrimSpace(trimmed[urlStart+1 : urlEnd])
		count++
		if safe := sanitizeExtCardURL(rawURL); safe != "" {
			if label == "" {
				label = safe
			}
			out = append(out, CardLink{
				Label: trimExtCardRunes(label, 80),
				URL:   safe,
			})
		}
		i = urlEnd + 1
	}
	if count == 0 {
		return nil, false
	}
	return out, true
}

func sanitizeExtCardURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return ""
	}
	return u.String()
}

func stripDegradeNoteSentence(note, target string) string {
	note = strings.TrimSpace(note)
	if note == "" || target == "" {
		return note
	}
	if note == target {
		return ""
	}
	parts := strings.Split(note, ". ")
	kept := make([]string, 0, len(parts))
	for i, part := range parts {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		if i < len(parts)-1 && !strings.HasSuffix(s, ".") {
			s += "."
		}
		if s == target {
			continue
		}
		kept = append(kept, s)
	}
	return strings.Join(kept, " ")
}

func trimExtCardRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}
