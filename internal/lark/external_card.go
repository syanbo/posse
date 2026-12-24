package lark

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"posse/internal/store"
)

const (
	maxExtCardFields          = 24
	maxExtCardLinks           = 12
	maxExtCardBody            = 4000
	maxExtCardTables          = 4
	maxExtCardTableRows       = 12
	maxExtCardTableCols       = 8
	maxExtCardPanels          = 6
	maxExtCardDisabledActions = 8
	maxExtCardHeaderTags      = 6
	maxExtCardPersons         = 12
)

// ParseExternalCard 把有权限收到的第三方飞书卡片事件解析为只读结构化快照和纯文本摘要。
// 兼容 Card 2.0、Card 1.0、模板卡片（template_id）、卡片实体（card_id）、缺字段、未知组件与纯文本降级；
// 严格剥离一切回调/表单动作，仅保留安全 http/https 外链，绝不编造不可靠原消息链接。
func ParseExternalCard(ev MessageEvent, fetched *FetchedMessage, senderName string) (*store.ExternalCard, string) {
	card := &store.ExternalCard{
		Platform:  "lark",
		Source:    strings.TrimSpace(senderName),
		MessageID: ev.MsgID(),
		ReadOnly:  true,
	}
	if card.Source == "" && fetched != nil {
		card.Source = strings.TrimSpace(fetched.Sender.Name)
		if card.Source == "" {
			card.Source = strings.TrimSpace(fetched.Sender.ID)
		}
	}
	if card.Source == "" {
		card.Source = strings.TrimSpace(ev.SenderID)
	}
	if ts := parseLarkTimestamp(ev.CreateTime); ts != nil {
		card.SentAt = ts
	} else if fetched != nil {
		card.SentAt = parseLarkTimestamp(fetched.CreateTime)
	}

	var candidates []string
	if fetched != nil && strings.TrimSpace(fetched.Content) != "" {
		candidates = append(candidates, strings.TrimSpace(fetched.Content))
	}
	if raw := strings.TrimSpace(ev.Content); raw != "" && !slices.Contains(candidates, raw) {
		candidates = append(candidates, raw)
	}
	if len(ev.RawContent) > 0 {
		raw := strings.TrimSpace(string(ev.RawContent))
		if raw != "" && !slices.Contains(candidates, raw) {
			candidates = append(candidates, raw)
		}
	}

	var degradeNotes []string
	addNote := func(note string) {
		note = strings.TrimSpace(note)
		if note != "" && !slices.Contains(degradeNotes, note) {
			degradeNotes = append(degradeNotes, note)
		}
	}

	parsedJSON := false
	var plainFallback string
	seenCand := map[string]bool{}
	for _, rawCand := range candidates {
		cand, wasJSONString := unwrapExternalCardCandidate(rawCand)
		if cand == "" || seenCand[cand] {
			continue
		}
		seenCand[cand] = true
		if strings.HasPrefix(cand, "{") {
			var root map[string]any
			if err := json.Unmarshal([]byte(cand), &root); err == nil && root != nil {
				parsedJSON = true
				mergeExternalCardJSON(card, root, addNote)
				continue
			}
			// 残缺或非法的 JSON 对象原文不能作为纯文本回退暴露到消息正文。
			continue
		}
		if wasJSONString {
			// 双重 JSON 编码的字符串载体不作为纯文本回退，避免污染展示内容。
			continue
		}
		if plainFallback == "" {
			plainFallback = cand
		}
	}

	parsedMarkup := false
	if !parsedJSON && plainFallback != "" {
		card.Fallback = trimExtRunes(plainFallback, maxExtCardBody)
		if store.ApplyExternalCardMarkup(card, plainFallback) {
			parsedMarkup = true
		} else {
			// 飞书接口返回了非结构化纯文本快照而非卡片结构，直接按纯文本降级展示
			card.Body = trimExtRunes(plainFallback, maxExtCardBody)
			card.Degraded = true
			addNote(store.ExternalCardTextSnapshotDegradeNote)
		}
	} else if plainFallback != "" && card.Body == "" && len(card.Fields) == 0 && len(card.Tables) == 0 && len(card.Panels) == 0 {
		if !store.ApplyExternalCardMarkup(card, plainFallback) {
			card.Body = trimExtRunes(plainFallback, maxExtCardBody)
		}
		card.Fallback = trimExtRunes(plainFallback, maxExtCardBody)
	}

	// JSON 内未提供显式 message_url 时，再以 mget 返回的飞书官方 message_app_link 兜底。
	if fetched != nil && card.MessageURL == "" {
		if safe := sanitizeExternalURL(fetched.MessageAppLink); safe != "" {
			card.MessageURL = safe
		}
	}

	if len(degradeNotes) > 0 {
		card.Degraded = true
		card.DegradeNote = strings.Join(degradeNotes, " ")
	}
	if card.Fallback == "" {
		card.Fallback = buildExternalCardPlainText(card)
	}

	plain := buildExternalCardPlainText(card)
	if plain == "" && plainFallback != "" {
		plain = plainFallback
	}
	// 无标题 <card> 解析出的 plain 不带 </card> 外壳；让 Fallback 与 plain 保持一致，
	// 避免后续 extractCardMessagePrefix 无法剥离正文尾缀而向模型重复注入卡片内容。
	if parsedMarkup && card.Title == "" && plain != "" {
		card.Fallback = trimExtRunes(plain, maxExtCardBody)
	}
	if card.Title == "" && card.Body == "" && len(card.Fields) == 0 && len(card.Tables) == 0 && len(card.Panels) == 0 && len(card.Links) == 0 && card.TemplateID == "" && card.CardID == "" && plain == "" {
		return nil, ""
	}
	return card, plain
}

// unwrapExternalCardCandidate 尝试解包一次双重 JSON 编码字符串，与 gateway.parseRawJSONMap 保持一致。
func unwrapExternalCardCandidate(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if strings.HasPrefix(raw, `"`) {
		var inner string
		if err := json.Unmarshal([]byte(raw), &inner); err == nil {
			return strings.TrimSpace(inner), true
		}
	}
	return raw, false
}

func mergeExternalCardJSON(card *store.ExternalCard, root map[string]any, addNote func(string)) {
	type fieldKey struct{ label, value string }
	seenFields := make(map[fieldKey]bool, len(card.Fields))
	for _, f := range card.Fields {
		seenFields[fieldKey{f.Label, f.Value}] = true
	}
	seenLinks := make(map[string]bool, len(card.Links))
	for _, l := range card.Links {
		seenLinks[l.URL] = true
	}
	addLink := func(label, rawURL string) {
		safe := sanitizeExternalURL(rawURL)
		if safe == "" || seenLinks[safe] || len(card.Links) >= maxExtCardLinks {
			return
		}
		seenLinks[safe] = true
		lbl := strings.TrimSpace(label)
		if lbl == "" {
			lbl = safe
		}
		card.Links = append(card.Links, store.CardLink{Label: trimExtRunes(lbl, 80), URL: safe})
	}
	addField := func(label, val string) {
		val = strings.TrimSpace(val)
		label = strings.TrimSpace(label)
		if val == "" && label == "" || len(card.Fields) >= maxExtCardFields {
			return
		}
		f := store.CardField{
			Label: trimExtRunes(label, 80),
			Value: trimExtRunes(val, 400),
		}
		k := fieldKey{f.Label, f.Value}
		if seenFields[k] {
			return
		}
		seenFields[k] = true
		card.Fields = append(card.Fields, f)
	}

	// 1. 兼容模板卡片 {"type":"template","data":{"template_id":...,"template_variable":{...}}}
	//    以及实体卡片 {"type":"card","data":{"card_id":...}}
	if typ, _ := root["type"].(string); typ != "" {
		data, _ := root["data"].(map[string]any)
		switch strings.ToLower(strings.TrimSpace(typ)) {
		case "template":
			if data != nil {
				if tid, _ := data["template_id"].(string); strings.TrimSpace(tid) != "" && card.TemplateID == "" {
					card.TemplateID = strings.TrimSpace(tid)
				}
				if vars, ok := data["template_variable"].(map[string]any); ok && len(vars) > 0 {
					extractTemplateVariables(vars, addField, addLink)
				}
			}
			card.Degraded = true
			addNote("Template card snapshot: only exposed template variables are visible.")
		case "card":
			if data != nil {
				if cid, _ := data["card_id"].(string); strings.TrimSpace(cid) != "" && card.CardID == "" {
					card.CardID = strings.TrimSpace(cid)
				}
			}
			card.Degraded = true
			addNote("Card entity snapshot: live server-side card body cannot be fetched without entity read permission.")
		}
	}
	if tid, _ := root["template_id"].(string); strings.TrimSpace(tid) != "" && card.TemplateID == "" {
		card.TemplateID = strings.TrimSpace(tid)
		card.Degraded = true
		addNote("Template card snapshot: only exposed template variables are visible.")
	}
	if cid, _ := root["card_id"].(string); strings.TrimSpace(cid) != "" && card.CardID == "" {
		card.CardID = strings.TrimSpace(cid)
		card.Degraded = true
		addNote("Card entity snapshot: live server-side card body cannot be fetched without entity read permission.")
	}

	// 若卡片显式携带可验证的原消息外链字段（绝不自行拼租户域名）
	for _, k := range []string{"message_url", "open_message_url"} {
		if rawURL, ok := root[k].(string); ok {
			if safe := sanitizeExternalURL(rawURL); safe != "" && card.MessageURL == "" {
				card.MessageURL = safe
			}
		}
	}

	// 2. 提取标题/副标题/主题色与标签（兼容 Card 2.0 header 与 Card 1.0 title）
	if hdr, ok := root["header"].(map[string]any); ok {
		if t := strings.TrimSpace(extractCardTextValue(hdr["title"])); t != "" && card.Title == "" {
			card.Title = trimExtRunes(t, 200)
		}
		if st := strings.TrimSpace(extractCardTextValue(hdr["subtitle"])); st != "" && card.Subtitle == "" {
			card.Subtitle = trimExtRunes(st, 200)
		}
		if tpl, _ := hdr["template"].(string); strings.TrimSpace(tpl) != "" && card.HeaderColor == "" {
			card.HeaderColor = normalizeExternalCardColor(tpl)
		}
		if tags, ok := hdr["text_tag_list"].([]any); ok {
			for _, rawTag := range tags {
				if len(card.HeaderTags) >= maxExtCardHeaderTags {
					break
				}
				tm, ok := rawTag.(map[string]any)
				if !ok {
					continue
				}
				txt := strings.TrimSpace(extractCardTextValue(tm["text"]))
				if txt != "" && !slices.Contains(card.HeaderTags, txt) {
					card.HeaderTags = append(card.HeaderTags, trimExtRunes(txt, 32))
				}
			}
		}
	}
	if card.Title == "" {
		if t, ok := root["title"].(string); ok && strings.TrimSpace(t) != "" {
			card.Title = trimExtRunes(strings.TrimSpace(t), 200)
		}
	}

	addDisabledAction := func(lbl string) {
		lbl = trimExtRunes(strings.TrimSpace(lbl), 48)
		if lbl == "" || len(card.DisabledActions) >= maxExtCardDisabledActions || slices.Contains(card.DisabledActions, lbl) {
			return
		}
		card.DisabledActions = append(card.DisabledActions, lbl)
	}
	addPerson := func(name string) {
		name = trimExtRunes(strings.TrimSpace(name), 48)
		if name == "" || len(card.Persons) >= maxExtCardPersons || slices.Contains(card.Persons, name) {
			return
		}
		card.Persons = append(card.Persons, name)
	}

	// 3. 递归遍历元素，抽取正文、字段、安全链接，忽略任何 callback/form 动作
	var bodyLines []string

	hasInteractiveOrUnknown := false
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 16 || v == nil {
			return
		}
		switch node := v.(type) {
		case []any:
			var inline []string
			allInline := true
			for _, item := range node {
				m, ok := item.(map[string]any)
				if !ok {
					allInline = false
					break
				}
				tag, _ := m["tag"].(string)
				switch tag {
				case "text":
					if txt, _ := m["text"].(string); txt != "" {
						inline = append(inline, txt)
						continue
					}
				case "a":
					txt, _ := m["text"].(string)
					href, _ := m["href"].(string)
					if safe := sanitizeExternalURL(href); safe != "" {
						addLink(txt, safe)
					}
					if strings.TrimSpace(txt) != "" {
						inline = append(inline, txt)
					}
					continue
				case "at":
					name, _ := m["user_name"].(string)
					if name == "" {
						name, _ = m["user_id"].(string)
					}
					if name != "" {
						inline = append(inline, "@"+name)
					}
					continue
				}
				allInline = false
				break
			}
			if allInline && len(inline) > 0 {
				if joined := strings.TrimSpace(strings.Join(inline, "")); joined != "" {
					bodyLines = append(bodyLines, joined)
				}
				return
			}
			for _, item := range node {
				walk(item, depth+1)
			}

		case map[string]any:
			tag, _ := node["tag"].(string)
			switch tag {
			case "markdown", "lark_md", "plain_text":
				if c, _ := node["content"].(string); strings.TrimSpace(c) != "" {
					bodyLines = append(bodyLines, strings.TrimSpace(c))
				}
				return
			case "text":
				if txt, _ := node["text"].(string); strings.TrimSpace(txt) != "" {
					bodyLines = append(bodyLines, strings.TrimSpace(txt))
				}
				return
			case "a":
				txt, _ := node["text"].(string)
				href, _ := node["href"].(string)
				addLink(txt, href)
				if strings.TrimSpace(txt) != "" {
					bodyLines = append(bodyLines, strings.TrimSpace(txt))
				}
				return
			case "div":
				if t := strings.TrimSpace(extractCardTextValue(node["text"])); t != "" {
					bodyLines = append(bodyLines, t)
				}
				if flds, ok := node["fields"].([]any); ok {
					for _, fi := range flds {
						fm, ok := fi.(map[string]any)
						if !ok {
							continue
						}
						txt := strings.TrimSpace(extractCardTextValue(fm["text"]))
						if txt == "" {
							continue
						}
						if k, v, ok := splitCardFieldKV(txt); ok {
							addField(k, v)
						} else {
							addField("", txt)
						}
					}
				}
				if extra, ok := node["extra"].(map[string]any); ok {
					walk(extra, depth+1)
				}
				return
			case "button":
				// 只读边界：绝不保留 callback 行为，仅把明确的安全跳转链接提取为 Links；
				// 无安全外链的交互按钮记录按钮名称供只读灰态提示。
				lbl := strings.TrimSpace(extractCardTextValue(node["text"]))
				linkURL := extractButtonSafeURL(node)
				if linkURL != "" {
					addLink(lbl, linkURL)
				} else {
					hasInteractiveOrUnknown = true
					addDisabledAction(lbl)
				}
				return
			case "collapsible_panel":
				// 折叠面板保留为结构化折叠区（默认收起），避免长堆栈/日志拍平撑爆聊天流。
				if len(card.Panels) < maxExtCardPanels {
					pTitle := ""
					if hdr, ok := node["header"].(map[string]any); ok {
						pTitle = strings.TrimSpace(extractCardTextValue(hdr["title"]))
					}
					var panelLines []string
					collectCardPlainLines(node["elements"], 0, &panelLines)
					pBody := trimExtRunes(strings.Join(panelLines, "\n"), 2000)
					if pTitle != "" || pBody != "" {
						card.Panels = append(card.Panels, store.CardPanel{
							Title: trimExtRunes(pTitle, 120),
							Body:  pBody,
						})
					}
					return
				}
				for _, key := range []string{"elements"} {
					if child, exists := node[key]; exists {
						walk(child, depth+1)
					}
				}
				return
			case "action", "note", "column_set", "column", "interactive_container", "form":
				if tag == "form" || tag == "interactive_container" {
					hasInteractiveOrUnknown = true
				}
				if hdr, ok := node["header"].(map[string]any); ok {
					if t := strings.TrimSpace(extractCardTextValue(hdr["title"])); t != "" {
						bodyLines = append(bodyLines, t)
					}
				}
				for _, key := range []string{"elements", "actions", "columns"} {
					if child, exists := node[key]; exists {
						walk(child, depth+1)
					}
				}
				return
			case "hr":
				return
			case "img":
				if alt := strings.TrimSpace(extractCardTextValue(node["alt"])); alt != "" {
					bodyLines = append(bodyLines, "["+alt+"]")
				}
				return
			case "person":
				if name, _ := node["user_name"].(string); strings.TrimSpace(name) != "" {
					addPerson(name)
				} else if id, _ := node["user_id"].(string); strings.TrimSpace(id) != "" {
					addPerson(id)
				}
				return
			case "person_list":
				if persons, ok := node["persons"].([]any); ok {
					for _, rawP := range persons {
						pm, ok := rawP.(map[string]any)
						if !ok {
							continue
						}
						if name, _ := pm["name"].(string); strings.TrimSpace(name) != "" {
							addPerson(name)
						} else if name, _ := pm["user_name"].(string); strings.TrimSpace(name) != "" {
							addPerson(name)
						} else if id, _ := pm["id"].(string); strings.TrimSpace(id) != "" {
							addPerson(id)
						}
					}
				}
				return
			case "table":
				if tbl, ok := extractStructuredCardTable(node); ok && len(card.Tables) < maxExtCardTables {
					card.Tables = append(card.Tables, tbl)
				} else {
					extractCardTable(node, addField)
				}
				return
			case "input", "select_static", "select_person", "date_picker", "picker_time", "picker_datetime", "overflow", "checker":
				hasInteractiveOrUnknown = true
				return
			default:
				if tag != "" {
					hasInteractiveOrUnknown = true
				}
				if tm, ok := node["text"].(map[string]any); ok {
					walk(tm, depth+1)
				}
				for _, key := range []string{"body", "elements", "fields", "actions", "columns"} {
					if child, exists := node[key]; exists {
						walk(child, depth+1)
					}
				}
			}
		}
	}

	if bodyNode, ok := root["body"]; ok {
		walk(bodyNode, 0)
	}
	if els, ok := root["elements"]; ok {
		walk(els, 0)
	}

	if len(bodyLines) > 0 && card.Body == "" {
		card.Body = trimExtRunes(strings.Join(bodyLines, "\n"), maxExtCardBody)
	}
	if hasInteractiveOrUnknown {
		card.Degraded = true
		addNote("Interactive buttons or unsupported components are omitted in read-only view.")
	}
	if card.Title == "" && card.Body == "" && len(card.Fields) == 0 && len(card.Tables) == 0 && len(card.Panels) == 0 && len(card.Links) == 0 {
		card.Degraded = true
		addNote("Card snapshot has missing or unrecognized fields.")
	}
}

func normalizeExternalCardColor(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "red", "carmine":
		return "red"
	case "orange":
		return "orange"
	case "yellow":
		return "yellow"
	case "green", "turquoise":
		return "green"
	case "wathet", "blue", "indigo":
		return "blue"
	case "violet", "purple":
		return "purple"
	case "grey", "gray", "default":
		return "grey"
	default:
		return ""
	}
}

func collectCardPlainLines(v any, depth int, out *[]string) {
	if depth > 10 || v == nil || len(*out) >= 40 {
		return
	}
	switch node := v.(type) {
	case []any:
		for _, item := range node {
			collectCardPlainLines(item, depth+1, out)
		}
	case map[string]any:
		if c, ok := node["content"].(string); ok && strings.TrimSpace(c) != "" {
			*out = append(*out, strings.TrimSpace(c))
			return
		}
		if t := strings.TrimSpace(extractCardTextValue(node["text"])); t != "" {
			*out = append(*out, t)
		}
		for _, k := range []string{"elements", "columns"} {
			if child, exists := node[k]; exists {
				collectCardPlainLines(child, depth+1, out)
			}
		}
	}
}

func extractStructuredCardTable(node map[string]any) (store.CardTable, bool) {
	rows, ok := node["rows"].([]any)
	if !ok || len(rows) == 0 {
		return store.CardTable{}, false
	}
	var colKeys []string
	var colTitles []string
	if rawCols, ok := node["columns"].([]any); ok {
		for _, rc := range rawCols {
			if len(colKeys) >= maxExtCardTableCols {
				break
			}
			cm, ok := rc.(map[string]any)
			if !ok {
				continue
			}
			name, _ := cm["name"].(string)
			if name == "" {
				continue
			}
			display, _ := cm["display_name"].(string)
			if strings.TrimSpace(display) == "" {
				display = name
			}
			colKeys = append(colKeys, name)
			colTitles = append(colTitles, trimExtRunes(display, 40))
		}
	}
	if len(colKeys) == 0 {
		if first, ok := rows[0].(map[string]any); ok {
			for k := range first {
				colKeys = append(colKeys, k)
			}
			slices.Sort(colKeys)
			if len(colKeys) > maxExtCardTableCols {
				colKeys = colKeys[:maxExtCardTableCols]
			}
			colTitles = slices.Clone(colKeys)
		}
	}
	if len(colKeys) == 0 {
		return store.CardTable{}, false
	}
	outRows := make([][]string, 0, min(len(rows), maxExtCardTableRows))
	for i, rr := range rows {
		if i >= maxExtCardTableRows {
			break
		}
		rm, ok := rr.(map[string]any)
		if !ok {
			continue
		}
		rowVals := make([]string, len(colKeys))
		hasAny := false
		for ci, k := range colKeys {
			if v, exists := rm[k]; exists && v != nil {
				s := strings.TrimSpace(extractCardTextValue(v))
				if s == "" {
					s = strings.TrimSpace(fmt.Sprint(v))
				}
				if s != "" {
					hasAny = true
					rowVals[ci] = trimExtRunes(s, 120)
				}
			}
		}
		if hasAny {
			outRows = append(outRows, rowVals)
		}
	}
	if len(outRows) == 0 {
		return store.CardTable{}, false
	}
	return store.CardTable{Columns: colTitles, Rows: outRows}, true
}

func extractTemplateVariables(vars map[string]any, addField func(label, val string), addLink func(label, rawURL string)) {
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := vars[k]
		var s string
		switch tv := v.(type) {
		case string:
			s = strings.TrimSpace(tv)
		case float64:
			s = strconv.FormatFloat(tv, 'f', -1, 64)
		case bool:
			s = strconv.FormatBool(tv)
		default:
			if b, err := json.Marshal(tv); err == nil {
				s = trimExtRunes(string(b), 160)
			}
		}
		if s == "" {
			continue
		}
		if safe := sanitizeExternalURL(s); safe != "" {
			addLink(k, safe)
		}
		addField(k, s)
	}
}

func extractCardTable(node map[string]any, addField func(label, val string)) {
	rows, ok := node["rows"].([]any)
	if !ok || len(rows) == 0 {
		return
	}
	var cols []string
	if rawCols, ok := node["columns"].([]any); ok {
		for _, rc := range rawCols {
			if cm, ok := rc.(map[string]any); ok {
				if name, _ := cm["name"].(string); name != "" {
					cols = append(cols, name)
				}
			}
		}
	}
	for i, rr := range rows {
		if i >= 6 {
			break
		}
		rm, ok := rr.(map[string]any)
		if !ok {
			continue
		}
		keys := cols
		if len(keys) == 0 {
			for k := range rm {
				keys = append(keys, k)
			}
			slices.Sort(keys)
		}
		var parts []string
		for _, k := range keys {
			if v, ok := rm[k]; ok {
				if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
					parts = append(parts, k+": "+s)
				}
			}
		}
		if len(parts) > 0 {
			addField(fmt.Sprintf("Row %d", i+1), strings.Join(parts, " · "))
		}
	}
}

func extractCardTextValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case map[string]any:
		if c, ok := t["content"].(string); ok && c != "" {
			return c
		}
		if txt, ok := t["text"].(string); ok && txt != "" {
			return txt
		}
	}
	return ""
}

func extractButtonSafeURL(node map[string]any) string {
	if u, _ := node["url"].(string); u != "" {
		if safe := sanitizeExternalURL(u); safe != "" {
			return safe
		}
	}
	if mu, ok := node["multi_url"].(map[string]any); ok {
		for _, k := range []string{"url", "pc_url", "android_url", "ios_url"} {
			if u, _ := mu[k].(string); u != "" {
				if safe := sanitizeExternalURL(u); safe != "" {
					return safe
				}
			}
		}
	}
	if behs, ok := node["behaviors"].([]any); ok {
		for _, b := range behs {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := bm["type"].(string); strings.EqualFold(strings.TrimSpace(typ), "open_url") {
				for _, k := range []string{"default_url", "pc_url", "android_url", "ios_url"} {
					if u, _ := bm[k].(string); u != "" {
						if safe := sanitizeExternalURL(u); safe != "" {
							return safe
						}
					}
				}
			}
		}
	}
	return ""
}

// sanitizeExternalURL 仅放行带有效 Host 的 http/https 链接，阻断 javascript:/data:/file: 等不安全协议。
func sanitizeExternalURL(raw string) string {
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

func splitCardFieldKV(s string) (string, string, bool) {
	// 匹配形如 "**环境**\nProd" 或 "**环境**: Prod"
	s = strings.TrimSpace(s)
	if lines := strings.SplitN(s, "\n", 2); len(lines) == 2 {
		k := strings.Trim(strings.TrimSpace(lines[0]), "*:` ")
		v := strings.TrimSpace(lines[1])
		if k != "" && v != "" && len([]rune(k)) <= 32 {
			return k, v, true
		}
	}
	for _, sep := range []string{"：", ":"} {
		if idx := strings.Index(s, sep); idx > 0 {
			k := strings.Trim(strings.TrimSpace(s[:idx]), "*:` ")
			v := strings.TrimSpace(s[idx+len(sep):])
			if k != "" && v != "" && len([]rune(k)) <= 24 && !strings.HasPrefix(v, "//") {
				return k, v, true
			}
		}
	}
	return "", "", false
}

func parseLarkTimestamp(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		var t time.Time
		if n > 1e12 {
			t = time.UnixMilli(n)
		} else {
			t = time.Unix(n, 0)
		}
		return &t
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return &t
	}
	return nil
}

func trimExtRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func buildExternalCardPlainText(c *store.ExternalCard) string {
	if c == nil {
		return ""
	}
	var lines []string
	if c.Subtitle != "" {
		lines = append(lines, c.Subtitle)
	}
	if c.Body != "" {
		lines = append(lines, c.Body)
	}
	for _, f := range c.Fields {
		if f.Label != "" {
			lines = append(lines, f.Label+": "+f.Value)
		} else if f.Value != "" {
			lines = append(lines, f.Value)
		}
	}
	for _, tbl := range c.Tables {
		for _, r := range tbl.Rows {
			var parts []string
			for i, v := range r {
				if v == "" {
					continue
				}
				if i < len(tbl.Columns) && tbl.Columns[i] != "" {
					parts = append(parts, tbl.Columns[i]+": "+v)
				} else {
					parts = append(parts, v)
				}
			}
			if len(parts) > 0 {
				lines = append(lines, strings.Join(parts, " · "))
			}
		}
	}
	for _, p := range c.Panels {
		if p.Title != "" && p.Body != "" {
			lines = append(lines, p.Title+"\n"+p.Body)
		} else if p.Title != "" {
			lines = append(lines, p.Title)
		} else if p.Body != "" {
			lines = append(lines, p.Body)
		}
	}
	for _, l := range c.Links {
		if l.Label != "" && l.Label != l.URL {
			lines = append(lines, fmt.Sprintf("[%s](%s)", l.Label, l.URL))
		} else {
			lines = append(lines, l.URL)
		}
	}
	bodyText := strings.TrimSpace(strings.Join(lines, "\n"))
	if c.Title != "" && bodyText != "" {
		return fmt.Sprintf("<card title=%q>\n%s\n</card>", c.Title, bodyText)
	}
	if c.Title != "" {
		return fmt.Sprintf("<card title=%q></card>", c.Title)
	}
	if bodyText != "" {
		return bodyText
	}
	if c.TemplateID != "" {
		return fmt.Sprintf("[Card template %s]", c.TemplateID)
	}
	if c.CardID != "" {
		return fmt.Sprintf("[Card entity %s]", c.CardID)
	}
	return ""
}
