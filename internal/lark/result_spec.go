package lark

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"posse/internal/store"
)

const (
	// maxCustomCardBytes 限制 Agent 声明的 Card 2.0 原始骨架体积，为 Posse 追加的页脚、按钮与协议开销预留余量。
	maxCustomCardBytes = 24000
	// maxFinalCardBytes 限制最终发往飞书的整张 Card 2.0 JSON 体积（严格低于飞书 30 KB 上限）。
	maxFinalCardBytes = 28500
)

var allowedCardHeaderTemplates = map[string]bool{
	"blue":      true,
	"wathet":    true,
	"turquoise": true,
	"green":     true,
	"yellow":    true,
	"orange":    true,
	"red":       true,
	"carmine":   true,
	"violet":    true,
	"purple":    true,
	"indigo":    true,
	"grey":      true,
	"default":   true,
}

type resultDirectivePayload struct {
	Card    json.RawMessage `json:"card,omitempty"`
	Actions []string        `json:"actions,omitempty"`
	Schema  string          `json:"schema,omitempty"`
	Header  json.RawMessage `json:"header,omitempty"`
	Body    json.RawMessage `json:"body,omitempty"`
	Config  json.RawMessage `json:"config,omitempty"`
}

// ParseResultDirective 解析并剥离回复末尾可选的 ```posse-lark JSON 块，提取自定义 Card 2.0 骨架与快捷按钮。
// 若未携带该块或 JSON 非法，原样返回正文；若块外无正文但卡片有效，自动提取可读 Markdown 兜底供桌面/手机端展示。
func ParseResultDirective(raw string) (cleanBody string, cardSpec string, actions []string) {
	prefix, jsonBlock, ok := splitTrailingPosseLarkBlock(raw)
	if !ok {
		return raw, "", nil
	}
	var payload resultDirectivePayload
	if err := json.Unmarshal([]byte(jsonBlock), &payload); err != nil {
		return raw, "", nil
	}
	actions = normalizeDirectiveActions(payload.Actions)

	rawCard := payload.Card
	if len(rawCard) == 0 && len(payload.Body) > 0 && (payload.Schema == "" || payload.Schema == "2.0") {
		top := map[string]any{
			"schema": "2.0",
			"body":   json.RawMessage(payload.Body),
		}
		if len(payload.Header) > 0 {
			top["header"] = json.RawMessage(payload.Header)
		}
		if len(payload.Config) > 0 {
			top["config"] = json.RawMessage(payload.Config)
		}
		if b, err := json.Marshal(top); err == nil {
			rawCard = b
		}
	}
	if len(rawCard) > 0 {
		if sanitized, ok := SanitizeResultCardSpec(rawCard); ok {
			cardSpec = sanitized
		}
	}
	if cardSpec == "" && len(actions) == 0 {
		return raw, "", nil
	}
	cleanBody = strings.TrimSpace(prefix)
	if cleanBody == "" && cardSpec != "" {
		cleanBody = extractCardFallbackText(cardSpec)
	}
	return cleanBody, cardSpec, actions
}

// StripPartialResultDirective 过滤流式草稿中已出现或尚未输出完毕的 ```posse-lark 尾块，避免进度卡闪现原始 JSON。
func StripPartialResultDirective(draft string) string {
	lines := strings.Split(draft, "\n")
	cut := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if _, ok := parsePosseLarkFenceOpen(lines[i]); ok {
			cut = i
			break
		}
	}
	if cut < 0 {
		return draft
	}
	return strings.TrimSpace(strings.Join(lines[:cut], "\n"))
}

// SanitizeResultCardSpec 校验并清洗 Agent 声明的飞书 Card 2.0 骨架：
// 强制 schema=2.0 与 update_multi=true，校验标题栏颜色白名单，并剥离元素内伪造的 callback 按钮。
func SanitizeResultCardSpec(raw []byte) (string, bool) {
	if len(raw) == 0 || len(raw) > maxCustomCardBytes*2 {
		return "", false
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return "", false
	}
	if schema, ok := doc["schema"].(string); ok && schema != "" && schema != "2.0" {
		return "", false
	}
	bodyMap, ok := doc["body"].(map[string]any)
	if !ok || bodyMap == nil {
		return "", false
	}
	rawElems, ok := bodyMap["elements"].([]any)
	if !ok || len(rawElems) == 0 {
		return "", false
	}
	cleanElems := sanitizeCardElements(rawElems)
	if len(cleanElems) == 0 {
		return "", false
	}

	out := map[string]any{
		"schema": "2.0",
		"config": sanitizeCardConfig(doc["config"]),
		"body":   sanitizeCardBody(bodyMap, cleanElems),
	}
	if hdr, ok := sanitizeCardHeader(doc["header"]); ok {
		out["header"] = hdr
	}
	b, err := json.Marshal(out)
	if err != nil || len(b) > maxCustomCardBytes {
		return "", false
	}
	return string(b), true
}

func sanitizeCardConfig(raw any) map[string]any {
	cfg := map[string]any{
		"wide_screen_mode": true,
		"update_multi":     true,
	}
	in, ok := raw.(map[string]any)
	if !ok {
		return cfg
	}
	for _, k := range []string{"enable_forward", "enable_forward_interaction", "summary", "locales", "width_mode"} {
		if v, exists := in[k]; exists {
			cfg[k] = v
		}
	}
	// 强制允许原地更新卡片，避免按钮收拢或刷新失效。
	cfg["wide_screen_mode"] = true
	cfg["update_multi"] = true
	return cfg
}

func sanitizeCardHeader(raw any) (map[string]any, bool) {
	in, ok := raw.(map[string]any)
	if !ok || len(in) == 0 {
		return nil, false
	}
	out := make(map[string]any, len(in))
	for _, k := range []string{"title", "subtitle", "text_tag_list", "icon", "ud_icon", "padding"} {
		if v, exists := in[k]; exists {
			out[k] = v
		}
	}
	if tmpl, ok := in["template"].(string); ok {
		tmpl = strings.ToLower(strings.TrimSpace(tmpl))
		if allowedCardHeaderTemplates[tmpl] {
			out["template"] = tmpl
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func sanitizeCardBody(bodyMap map[string]any, cleanElems []any) map[string]any {
	out := map[string]any{
		"elements": cleanElems,
	}
	for _, k := range []string{"direction", "padding", "vertical_spacing", "horizontal_spacing"} {
		if v, exists := bodyMap[k]; exists {
			out[k] = v
		}
	}
	return out
}

func sanitizeCardElements(elems []any) []any {
	out := make([]any, 0, len(elems))
	for _, item := range elems {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if cleaned, keep := sanitizeCardElement(m); keep {
			out = append(out, cleaned)
		}
	}
	return out
}

func sanitizeCardElement(m map[string]any) (map[string]any, bool) {
	tag, _ := m["tag"].(string)
	if tag == "" {
		return nil, false
	}
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}

	// 阻止 Agent 在自定义元素里伪造 Posse 内部回调按钮；仅允许保留纯跳转链接类按钮，交互动作统一走 actions 链路。
	if tag == "button" {
		if !stripCallbackBehaviors(cp) {
			return nil, false
		}
		return cp, true
	}

	if sub, ok := cp["elements"].([]any); ok {
		cleaned := sanitizeCardElements(sub)
		if len(cleaned) == 0 && (tag == "column" || tag == "collapsible_panel" || tag == "interactive_container" || tag == "form") {
			return nil, false
		}
		cp["elements"] = cleaned
	}
	if tag == "collapsible_panel" {
		ensureCollapsiblePanelAffordance(cp)
	}
	// 仅 column_set 的 columns 子项是带 tag="column" 的布局元素；table 的 columns 是表头列定义（无 tag），需原样保留。
	if tag == "column_set" {
		if cols, ok := cp["columns"].([]any); ok {
			newCols := make([]any, 0, len(cols))
			for _, col := range cols {
				cm, ok := col.(map[string]any)
				if !ok {
					continue
				}
				if cleanedCol, keep := sanitizeCardElement(cm); keep {
					newCols = append(newCols, cleanedCol)
				}
			}
			if len(newCols) == 0 {
				return nil, false
			}
			cp["columns"] = newCols
		}
	}
	if acts, ok := cp["actions"].([]any); ok {
		cleaned := sanitizeCardElements(acts)
		if len(cleaned) == 0 {
			return nil, false
		}
		cp["actions"] = cleaned
	}
	if extra, ok := cp["extra"].(map[string]any); ok {
		if cleanedExtra, keep := sanitizeCardElement(extra); keep {
			cp["extra"] = cleanedExtra
		} else {
			delete(cp, "extra")
		}
	}
	// 任意交互组件（interactive_container / select / picker / overflow / checker 等）均剥离伪造的 callback 行为与 value。
	if _, hasBeh := cp["behaviors"]; hasBeh {
		stripCallbackBehaviors(cp)
	}
	if _, hasVal := cp["value"]; hasVal {
		delete(cp, "value")
	}
	return cp, true
}

// ensureCollapsiblePanelAffordance 为缺省样式的折叠面板补齐折叠箭头与轻边框，
// 避免飞书客户端把未配 icon/border 的收起态渲染成无交互提示的裸文字。
func ensureCollapsiblePanelAffordance(cp map[string]any) {
	hasValidMap := func(m map[string]any, key string) bool {
		sub, ok := m[key].(map[string]any)
		return ok && len(sub) > 0
	}
	hasNonEmptyStr := func(m map[string]any, key string) bool {
		s, ok := m[key].(string)
		return ok && strings.TrimSpace(s) != ""
	}

	if !hasValidMap(cp, "border") {
		delete(cp, "border")
		if !hasNonEmptyStr(cp, "background_color") {
			delete(cp, "background_color")
			cp["border"] = map[string]any{
				"color":         "grey",
				"corner_radius": "6px",
			}
		}
	}
	if !hasNonEmptyStr(cp, "padding") {
		cp["padding"] = "8px 12px 8px 12px"
	}
	hdr, ok := cp["header"].(map[string]any)
	if !ok || len(hdr) == 0 {
		return
	}
	hcp := make(map[string]any, len(hdr)+4)
	for k, v := range hdr {
		hcp[k] = v
	}
	if !hasNonEmptyStr(hcp, "vertical_align") {
		hcp["vertical_align"] = "center"
	}
	if !hasValidMap(hcp, "icon") {
		hcp["icon"] = map[string]any{
			"tag":   "standard_icon",
			"token": "down-small-ccm_outlined",
			"color": "grey",
			"size":  "16px 16px",
		}
		if !hasNonEmptyStr(hcp, "icon_position") {
			hcp["icon_position"] = "right"
		}
		if hcp["icon_expanded_angle"] == nil {
			hcp["icon_expanded_angle"] = -180
		}
	}
	cp["header"] = hcp
}

// stripCallbackBehaviors 移除按钮或容器上的 callback 行为；对 button 而言，若移除后不再具备跳转行为则返回 false 整枚剔除。
func stripCallbackBehaviors(m map[string]any) bool {
	delete(m, "value")
	if rawBeh, ok := m["behaviors"].([]any); ok {
		kept := make([]any, 0, len(rawBeh))
		for _, b := range rawBeh {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := bm["type"].(string); strings.EqualFold(strings.TrimSpace(typ), "callback") {
				continue
			}
			kept = append(kept, bm)
		}
		if len(kept) == 0 {
			delete(m, "behaviors")
		} else {
			m["behaviors"] = kept
		}
	}
	if tag, _ := m["tag"].(string); tag == "button" {
		_, hasBeh := m["behaviors"]
		_, hasURL := m["url"]
		_, hasMultiURL := m["multi_url"]
		return hasBeh || hasURL || hasMultiURL
	}
	return true
}

func normalizeDirectiveActions(in []string) []string {
	var out []string
	for _, a := range in {
		a = strings.Join(strings.Fields(a), " ")
		if a == "" || strings.HasPrefix(a, "__posse_") {
			continue
		}
		if utf8.RuneCountInString(a) > store.MaxResultActionLen {
			r := []rune(a)
			a = strings.TrimSpace(string(r[:store.MaxResultActionLen]))
		}
		if a == "" || slices.Contains(out, a) {
			continue
		}
		out = append(out, a)
		if len(out) >= store.MaxResultActions {
			break
		}
	}
	return out
}

func splitTrailingPosseLarkBlock(raw string) (prefix, content string, ok bool) {
	trimmed := strings.TrimRight(raw, " \t\r\n")
	if trimmed == "" {
		return "", "", false
	}
	lines := strings.Split(trimmed, "\n")
	lastLine := strings.TrimSpace(lines[len(lines)-1])
	closeTicks := countLeadingBackticks(lastLine)
	if closeTicks < 3 || len(lastLine) != closeTicks {
		return "", "", false
	}
	for i := len(lines) - 2; i >= 0; i-- {
		openTicks, matched := parsePosseLarkFenceOpen(lines[i])
		if matched && openTicks == closeTicks {
			prefix = strings.Join(lines[:i], "\n")
			content = strings.TrimSpace(strings.Join(lines[i+1:len(lines)-1], "\n"))
			if content == "" {
				return "", "", false
			}
			return prefix, content, true
		}
		// 遇到同长度或更长的其他围栏开头说明末尾代码块不是 posse-lark，直接停止回溯避免跨块误匹配。
		lineTrim := strings.TrimSpace(lines[i])
		if n := countLeadingBackticks(lineTrim); n >= closeTicks {
			return "", "", false
		}
	}
	return "", "", false
}

func parsePosseLarkFenceOpen(line string) (ticks int, ok bool) {
	s := strings.TrimSpace(line)
	n := countLeadingBackticks(s)
	if n < 3 {
		return 0, false
	}
	info := strings.ToLower(strings.TrimSpace(s[n:]))
	if info != "posse-lark" {
		return 0, false
	}
	return n, true
}

func countLeadingBackticks(s string) int {
	n := 0
	for n < len(s) && s[n] == '`' {
		n++
	}
	return n
}

// extractCardFallbackText 从自定义 Card 2.0 骨架提取可读纯文本/Markdown，供桌面端讨论与单行摘要兜底使用。
func extractCardFallbackText(cardSpec string) string {
	var doc map[string]any
	if err := json.Unmarshal([]byte(cardSpec), &doc); err != nil {
		return ""
	}
	var parts []string
	if hdr, ok := doc["header"].(map[string]any); ok {
		if title := extractTextContent(hdr["title"]); title != "" {
			parts = append(parts, "**"+title+"**")
		}
		if sub := extractTextContent(hdr["subtitle"]); sub != "" {
			parts = append(parts, sub)
		}
	}
	if body, ok := doc["body"].(map[string]any); ok {
		if elems, ok := body["elements"].([]any); ok {
			collectElementText(elems, &parts)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func extractTextContent(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if s, ok := x["content"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func collectElementText(elems []any, out *[]string) {
	for _, item := range elems {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if c := extractTextContent(m["content"]); c != "" {
			*out = append(*out, c)
		}
		if t := extractTextContent(m["text"]); t != "" {
			*out = append(*out, t)
		}
		if hdr, ok := m["header"].(map[string]any); ok {
			if t := extractTextContent(hdr["title"]); t != "" {
				*out = append(*out, "**"+t+"**")
			}
		}
		if sub, ok := m["elements"].([]any); ok {
			collectElementText(sub, out)
		}
		if cols, ok := m["columns"].([]any); ok {
			collectElementText(cols, out)
		}
	}
}
