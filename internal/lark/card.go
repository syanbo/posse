package lark

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"posse/internal/errtext"
	"posse/internal/store"
)

const (
	maxCardMarkdownBytes   = 18000 // 给 Card 2.0 外壳和按钮留足余量，保证整卡远小于飞书 30 KB 限制
	archivedActionSentinel = "__posse_archived__"
)

func tr(en string) string {
	return errtext.MessageIn(errtext.SystemLang(), en)
}

func trErr(err error) string {
	return errtext.TextIn(errtext.SystemLang(), err)
}

func card20(title, template string, elements []any) string {
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"wide_screen_mode": true,
			"update_multi":     true,
		},
		"header": map[string]any{
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
			"template": template,
		},
		"body": map[string]any{
			"elements": elements,
		},
	}
	b, _ := json.Marshal(card)
	return string(b)
}

func mdElement(content string) map[string]any {
	return map[string]any{
		"tag":     "markdown",
		"content": content,
	}
}

func cbButton(label, typ string, value map[string]any) map[string]any {
	return map[string]any{
		"tag":  "button",
		"type": typ,
		"size": "small",
		"text": map[string]any{
			"tag":     "plain_text",
			"content": label,
		},
		"behaviors": []any{
			map[string]any{
				"type":  "callback",
				"value": value,
			},
		},
	}
}

func disabledButton(label string) map[string]any {
	return map[string]any{
		"tag":      "button",
		"type":     "default",
		"size":     "small",
		"disabled": true,
		"text": map[string]any{
			"tag":     "plain_text",
			"content": label,
		},
	}
}

func buttonRow(buttons ...map[string]any) map[string]any {
	cols := make([]any, 0, len(buttons))
	for _, b := range buttons {
		cols = append(cols, map[string]any{
			"tag":      "column",
			"width":    "auto",
			"elements": []any{b},
		})
	}
	return map[string]any{
		"tag":                "column_set",
		"flex_mode":          "none",
		"horizontal_spacing": "small",
		"columns":            cols,
	}
}

// FormatDuration 格式化紧凑耗时（如 18s、2m 15s）。
func FormatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	mins := sec / 60
	rem := sec % 60
	if mins < 60 {
		if rem == 0 {
			return fmt.Sprintf("%dm", mins)
		}
		return fmt.Sprintf("%dm %ds", mins, rem)
	}
	hours := mins / 60
	m := mins % 60
	if m == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, m)
}

// FormatModelLabel 将 agent 名、模型名和思考档位格式化为飞书卡片展示标签：
// 优先显示模型名与思考档位；若模型名末尾已自带相同档位括号（如 "Gemini 4 Neon (Medium)"），
// 不重复追加；若配置了不同档位则替换末尾旧档位括号；无模型名时回退到 agent 名。
func FormatModelLabel(agentName, model, effort string) string {
	agentName = strings.TrimSpace(agentName)
	model = stripContextParen(strings.TrimSpace(model))
	effort = strings.TrimSpace(effort)
	if model == "" {
		if agentName != "" && effort != "" {
			return fmt.Sprintf("%s (%s)", agentName, effort)
		}
		return agentName
	}
	if effort == "" {
		return model
	}
	base, trailing := splitTrailingEffortParen(model)
	if trailing != "" {
		if strings.EqualFold(trailing, effort) {
			return model
		}
		return fmt.Sprintf("%s (%s)", base, effort)
	}
	return fmt.Sprintf("%s (%s)", model, effort)
}

func stripContextParen(s string) string {
	if !strings.HasSuffix(s, ")") {
		return s
	}
	open := strings.LastIndex(s, "(")
	if open < 0 {
		return s
	}
	inner := strings.ToLower(strings.TrimSpace(s[open+1 : len(s)-1]))
	if strings.Contains(inner, "context") {
		return strings.TrimSpace(s[:open])
	}
	return s
}

func splitTrailingEffortParen(s string) (base, effort string) {
	if !strings.HasSuffix(s, ")") {
		return s, ""
	}
	open := strings.LastIndex(s, "(")
	if open <= 0 {
		return s, ""
	}
	inner := strings.TrimSpace(s[open+1 : len(s)-1])
	switch strings.ToLower(inner) {
	case "low", "medium", "med", "high", "xhigh", "extra", "max", "ultra", "minimal", "none":
		return strings.TrimSpace(s[:open]), inner
	}
	return s, ""
}

func cardTitle(botName, agentName, wsLabel, state string) string {
	parts := []string{}
	if botName != "" {
		parts = append(parts, botName)
	}
	if agentName != "" {
		parts = append(parts, agentName)
	}
	if wsLabel != "" {
		parts = append(parts, wsLabel)
	}
	head := strings.Join(parts, " · ")
	if state != "" {
		if head != "" {
			return head + " — " + state
		}
		return state
	}
	return head
}

// ProgressCardOptions 控制进度卡片的等待审批提示与外部脱敏展示。
type ProgressCardOptions struct {
	PendingApproval      bool // 当前轮次正挂起等待管理员审批
	ApprovalNotifyFailed bool // 飞书审批卡发送失败，提示改在桌面/手机端处理
	MaskSensitive        bool // 外部触发会话：隐藏 toolInput 与本机路径细节
}

// BuildProgressCard 生成执行中的实时进度卡片（带耗时、当前工具/状态行与停止按钮；排队等待前序轮次时附加「中止前序并执行」按钮）。
func BuildProgressCard(botID, botName, agentName, wsLabel, execID, stateLabel, elapsed, tool, toolInput, phase string, subagents int, interruptPrevID string) string {
	return BuildProgressCardWithDraft(botID, botName, agentName, wsLabel, execID, stateLabel, elapsed, tool, toolInput, phase, "", subagents, interruptPrevID)
}

// BuildProgressCardWithDraft 在进度卡中附带原生会话的实时流式草稿片段（自动过滤 NO_REPLY 静默标记）。
func BuildProgressCardWithDraft(botID, botName, agentName, wsLabel, execID, stateLabel, elapsed, tool, toolInput, phase, draft string, subagents int, interruptPrevID string) string {
	return BuildProgressCardWithOptions(botID, botName, agentName, wsLabel, execID, stateLabel, elapsed, tool, toolInput, phase, draft, subagents, interruptPrevID, ProgressCardOptions{})
}

// BuildProgressCardWithOptions 生成执行中进度卡，支持等待管理员审批状态与外部脱敏模板（隐藏 toolInput）。
func BuildProgressCardWithOptions(botID, botName, agentName, wsLabel, execID, stateLabel, elapsed, tool, toolInput, phase, draft string, subagents int, interruptPrevID string, opts ProgressCardOptions) string {
	var lines []string
	meta := stateLabel
	if elapsed != "" {
		meta += "  " + elapsed
	}
	if subagents > 0 {
		meta += fmt.Sprintf("  (+%d %s)", subagents, tr("subagents"))
	}
	lines = append(lines, "**"+meta+"**")
	if opts.PendingApproval {
		if opts.ApprovalNotifyFailed {
			lines = append(lines, "⏳ **"+tr("Waiting for admin approval…")+"**\n"+tr("Approval notification failed; please handle in Posse desktop or mobile."))
		} else {
			lines = append(lines, "⏳ **"+tr("Waiting for admin approval…")+"**")
		}
	} else {
		switch {
		case tool != "" && toolInput != "" && !opts.MaskSensitive:
			lines = append(lines, fmt.Sprintf("`%s` `%s`", tool, oneLine(toolInput, 120)))
		case tool != "":
			lines = append(lines, fmt.Sprintf("`%s`", tool))
		case phase != "":
			lines = append(lines, phase)
		default:
			lines = append(lines, tr("Working in Posse…"))
		}
	}
	if d := strings.TrimSpace(StripPartialResultDirective(draft)); d != "" && !isNoReplyBody(d) {
		const maxRunes = 600
		if r := []rune(d); len(r) > maxRunes {
			d = "…" + string(r[len(r)-maxRunes:])
		}
		lines = append(lines, "---", d)
	}
	var btns []map[string]any
	if interruptPrevID != "" {
		btns = append(btns, cbButton(tr("Interrupt previous & run"), "primary_filled", map[string]any{
			"action":     "exec_interrupt_prev",
			"botId":      botID,
			"execId":     execID,
			"prevExecId": interruptPrevID,
		}))
	}
	btns = append(btns, cbButton(tr("Stop"), "danger", map[string]any{
		"action": "exec_stop",
		"botId":  botID,
		"execId": execID,
	}))
	elems := []any{
		mdElement(strings.Join(lines, "\n")),
		buttonRow(btns...),
	}
	titleWS := wsLabel
	if opts.MaskSensitive {
		titleWS = ""
	}
	headerState := tr("Running")
	headerColor := "blue"
	if opts.PendingApproval {
		headerState = tr("Waiting for approval")
		headerColor = "orange"
	}
	return card20(cardTitle(botName, agentName, titleWS, headerState), headerColor, elems)
}

// BuildProgressClosedCard 把最初的进度卡片收拢成一行完结回执（移除停止按钮），最终结论另发一条新卡片到对话底部。
func BuildProgressClosedCard(botName, agentName, wsLabel, outcome, elapsed string, traceCount int) string {
	label := tr("Done")
	note := tr("Reply sent below.")
	switch outcome {
	case "failed", "interrupted":
		label = tr("Failed")
		note = tr("Details sent below.")
	case "stopped", "cancelled":
		label = tr("Stopped")
		note = ""
	case "merged":
		label = tr("Merged")
		note = tr("Merged into the previous round.")
	case "skipped":
		label = tr("Skipped")
		note = tr("No reply needed.")
	}
	parts := []string{label}
	if elapsed != "" {
		parts = append(parts, elapsed)
	}
	if traceCount > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", traceCount, tr("tool calls")))
	}
	if note != "" {
		parts = append(parts, note)
	}
	return card20(cardTitle(botName, agentName, wsLabel, label), "grey", []any{
		mdElement(strings.Join(parts, " · ")),
	})
}

const (
	ResultActionStateWorking = "working"
	ResultActionStateDone    = "done"
	ResultActionStateFailed  = "failed"
	ResultActionStateStopped = "stopped"
)

// ResultCardOptions 携带结果卡页脚的附加运行态指标（如会话上下文占用百分比）、本轮派出的托管子任务快照与快捷按钮执行状态。
type ResultCardOptions struct {
	ContextPct      *int
	DispatchedTasks []OriginTaskRef
	ActionState     string // "" | working | done | failed | stopped
	ActionActor     string
}

// BuildResultCard 生成执行结束后的最终结果卡片；若正文超长返回 truncated=true 供调用方补发完整 .md 文件。
// 成功完结且提供 actions 时，在底部渲染一次性快捷后续按钮；点击触发或归档后传入 actedAction 收拢按钮并展示状态。
func BuildResultCard(botID, botName, agentName, wsLabel, execID, outcome, elapsed string, traceCount int, body string, actions []string, actedAction string) (card string, truncated bool) {
	card, truncated, _ = BuildResultCardWithOptions(botID, botName, agentName, wsLabel, execID, outcome, elapsed, traceCount, body, "", actions, actedAction, ResultCardOptions{})
	return card, truncated
}

// BuildResultCardWithSpec 在 BuildResultCard 基础上支持合并 Agent 声明的富组件 Card 2.0 骨架（cardSpec）。
// 当 outcome=="done" 且 cardSpec 有效且总体积未超限时采用自定义卡片并在底部追加页脚和快捷按钮，
// custom=true 表示实际使用了自定义富组件卡片，供网关在飞书拒卡时自动降级回普通 Markdown 卡片。
func BuildResultCardWithSpec(botID, botName, agentName, wsLabel, execID, outcome, elapsed string, traceCount int, body, cardSpec string, actions []string, actedAction string) (card string, truncated bool, custom bool) {
	return BuildResultCardWithOptions(botID, botName, agentName, wsLabel, execID, outcome, elapsed, traceCount, body, cardSpec, actions, actedAction, ResultCardOptions{})
}

// BuildResultCardWithOptions 在 BuildResultCardWithSpec 基础上支持附带页脚运行态指标（如上下文占用百分比）。
func BuildResultCardWithOptions(botID, botName, agentName, wsLabel, execID, outcome, elapsed string, traceCount int, body, cardSpec string, actions []string, actedAction string, opts ResultCardOptions) (card string, truncated bool, custom bool) {
	if outcome == "done" && strings.TrimSpace(cardSpec) != "" {
		if richCard, ok := buildCustomResultCard(botID, botName, agentName, wsLabel, execID, elapsed, traceCount, cardSpec, actions, actedAction, opts); ok {
			return richCard, false, true
		}
	}
	template := "green"
	label := tr("Done")
	switch outcome {
	case "failed", "interrupted":
		template = "red"
		label = tr("Failed")
	case "stopped", "cancelled":
		template = "grey"
		label = tr("Stopped")
	}
	var taskNote string
	var taskElems []any
	if outcome == "done" && len(actions) == 0 && actedAction == "" && len(opts.DispatchedTasks) > 0 {
		if dtTmpl, dtLabel, dtNote, dtElems, ok := resolveDispatchedTaskControls(botID, execID, opts.DispatchedTasks); ok {
			template = dtTmpl
			label = dtLabel
			taskNote = dtNote
			taskElems = dtElems
		}
	}
	body = strings.TrimSpace(body)
	// 仅对单行短系统失败/中断原因走 errtext 本地化，避免误改多行 Markdown 失败报告正文。
	if outcome != "done" && body != "" && !strings.Contains(body, "\n") && len(body) <= 256 {
		body = tr(body)
	}
	if body == "" {
		body = "(" + label + ")"
	}
	if len(body) > maxCardMarkdownBytes {
		truncated = true
		body = truncateUTF8(body, maxCardMarkdownBytes-160) + "\n\n---\n*" + tr("Output truncated; full report attached as Markdown file.") + "*"
	}
	elems := []any{mdElement(body)}
	if taskNote != "" {
		elems = append(elems, mdElement("<font color='grey'>"+taskNote+"</font>"))
	}
	elems = append(elems, resultFooterElements(elapsed, traceCount, opts.ContextPct)...)
	if len(taskElems) > 0 {
		elems = append(elems, taskElems...)
	} else {
		elems = append(elems, resultActionElementsWithOptions(botID, execID, outcome, actions, actedAction, opts)...)
	}
	return card20(cardTitle(botName, agentName, wsLabel, label), template, elems), truncated, false
}

func buildCustomResultCard(botID, botName, agentName, wsLabel, execID, elapsed string, traceCount int, cardSpec string, actions []string, actedAction string, opts ResultCardOptions) (string, bool) {
	sanitized, ok := SanitizeResultCardSpec([]byte(cardSpec))
	if !ok {
		return "", false
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(sanitized), &doc); err != nil {
		return "", false
	}
	bodyMap, ok := doc["body"].(map[string]any)
	if !ok {
		return "", false
	}
	elems, ok := bodyMap["elements"].([]any)
	if !ok || len(elems) == 0 {
		return "", false
	}

	var taskNote string
	var taskElems []any
	taskTmpl, taskLabel := "", ""
	if len(actions) == 0 && actedAction == "" && len(opts.DispatchedTasks) > 0 {
		if dtTmpl, dtLabel, dtNote, dtElems, ok := resolveDispatchedTaskControls(botID, execID, opts.DispatchedTasks); ok {
			taskTmpl, taskLabel, taskNote, taskElems = dtTmpl, dtLabel, dtNote, dtElems
		}
	}

	hdr, hasCustomHeader := doc["header"].(map[string]any)
	customTitle := ""
	if hasCustomHeader {
		customTitle = extractTextContent(hdr["title"])
	}
	if customTitle == "" {
		template := "green"
		label := tr("Done")
		if taskTmpl != "" {
			template = taskTmpl
			label = taskLabel
		} else if hasCustomHeader {
			if t, ok := hdr["template"].(string); ok && allowedCardHeaderTemplates[t] {
				template = t
			}
		}
		if !hasCustomHeader {
			hdr = map[string]any{}
		}
		hdr["title"] = map[string]any{
			"tag":     "plain_text",
			"content": cardTitle(botName, agentName, wsLabel, label),
		}
		hdr["template"] = template
		doc["header"] = hdr
	} else if taskTmpl != "" {
		hdr["template"] = taskTmpl
		doc["header"] = hdr
		if taskNote == "" && taskLabel != "" && taskTmpl != "blue" {
			taskNote = taskLabel
		}
	} else if len(actions) == 0 && actedAction == "" && len(opts.DispatchedTasks) > 0 {
		// 自定义派单受理卡自带蓝头时，子任务全部完成后显式切回绿头，避免卡面一直停在蓝头
		hdr["template"] = "green"
		doc["header"] = hdr
	} else if _, hasTmpl := hdr["template"]; !hasTmpl {
		hdr["template"] = "green"
	}

	var footerParts []string
	if customTitle != "" {
		if idMeta := cardIdentityMeta(botName, agentName, wsLabel); idMeta != "" {
			footerParts = append(footerParts, idMeta)
		}
	}
	if elapsed != "" {
		footerParts = append(footerParts, elapsed)
	}
	if traceCount > 0 {
		footerParts = append(footerParts, fmt.Sprintf("%d %s", traceCount, tr("tool calls")))
	}
	if s := formatContextPct(opts.ContextPct); s != "" {
		footerParts = append(footerParts, s)
	}
	if taskNote != "" {
		elems = append(elems, mdElement("<font color='grey'>"+taskNote+"</font>"))
	}
	if len(footerParts) > 0 {
		elems = append(elems, mdElement("<font color='grey'>"+strings.Join(footerParts, " · ")+"</font>"))
	}
	if len(taskElems) > 0 {
		elems = append(elems, taskElems...)
	} else {
		elems = append(elems, resultActionElementsWithOptions(botID, execID, "done", actions, actedAction, opts)...)
	}
	bodyMap["elements"] = elems
	doc["body"] = bodyMap

	b, err := json.Marshal(doc)
	if err != nil || len(b) > maxFinalCardBytes {
		return "", false
	}
	return string(b), true
}

func cardIdentityMeta(botName, agentName, wsLabel string) string {
	var parts []string
	if s := strings.TrimSpace(botName); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(agentName); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(wsLabel); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, " · ")
}

func formatContextPct(pct *int) string {
	if pct == nil {
		return ""
	}
	v := *pct
	if v < 0 {
		v = 0
	} else if v > 100 {
		v = 100
	}
	return fmt.Sprintf("%s %d%%", tr("Context"), v)
}

func resultFooterElements(elapsed string, traceCount int, contextPct *int) []any {
	var footerParts []string
	if elapsed != "" {
		footerParts = append(footerParts, elapsed)
	}
	if traceCount > 0 {
		footerParts = append(footerParts, fmt.Sprintf("%d %s", traceCount, tr("tool calls")))
	}
	if s := formatContextPct(contextPct); s != "" {
		footerParts = append(footerParts, s)
	}
	if len(footerParts) == 0 {
		return nil
	}
	return []any{mdElement("<font color='grey'>" + strings.Join(footerParts, " · ") + "</font>")}
}

func resultActionElements(botID, execID, outcome string, actions []string, actedAction string) []any {
	return resultActionElementsWithOptions(botID, execID, outcome, actions, actedAction, ResultCardOptions{})
}

func resultActionElementsWithOptions(botID, execID, outcome string, actions []string, actedAction string, opts ResultCardOptions) []any {
	var elems []any
	if outcome == "failed" || outcome == "interrupted" || outcome == "stopped" {
		elems = append(elems, buttonRow(cbButton(tr("Retry"), "primary_filled", map[string]any{
			"action": "exec_retry",
			"botId":  botID,
			"execId": execID,
		})))
		return elems
	}
	if outcome != "done" {
		return nil
	}
	switch {
	case actedAction == archivedActionSentinel:
		elems = append(elems, mdElement("<font color='grey'>"+tr("This conversation was archived by /new; send a new message instead.")+"</font>"))
	case actedAction != "":
		label := oneLine(actedAction, store.MaxResultActionLen)
		switch opts.ActionState {
		case ResultActionStateWorking:
			elems = append(elems, buttonRow(disabledButton(fmt.Sprintf("%s · %s", label, tr("Working…")))))
		case ResultActionStateDone:
			doneLabel := fmt.Sprintf("✓ %s · %s", label, tr("Done"))
			if actor := sanitizeCardNoteName(opts.ActionActor); actor != "" {
				doneLabel = fmt.Sprintf("✓ %s · %s (%s)", label, tr("Done"), actor)
			}
			elems = append(elems, buttonRow(disabledButton(doneLabel)))
		default:
			safeAct := strings.ReplaceAll(label, "`", "'")
			elems = append(elems, mdElement(fmt.Sprintf("**%s**: `%s`", tr("Triggered"), safeAct)))
		}
	case len(actions) > 0:
		switch opts.ActionState {
		case ResultActionStateFailed:
			elems = append(elems, mdElement("<font color='red'>"+tr("Action failed; tap to retry.")+"</font>"))
		case ResultActionStateStopped:
			elems = append(elems, mdElement("<font color='grey'>"+tr("Action stopped; tap to retry.")+"</font>"))
		}
		if shouldStackChoices(actions) {
			for i, act := range actions {
				typ := "default"
				if i == 0 {
					typ = "primary_filled"
				}
				btn := cbButton(oneLine(act, store.MaxResultActionLen), typ, map[string]any{
					"action": "result_action",
					"botId":  botID,
					"execId": execID,
					"idx":    strconv.Itoa(i),
				})
				btn["width"] = "fill"
				elems = append(elems, btn)
			}
		} else {
			btns := make([]map[string]any, 0, len(actions))
			for i, act := range actions {
				typ := "default"
				if i == 0 {
					typ = "primary_filled"
				}
				btns = append(btns, cbButton(oneLine(act, store.MaxResultActionLen), typ, map[string]any{
					"action": "result_action",
					"botId":  botID,
					"execId": execID,
					"idx":    strconv.Itoa(i),
				}))
			}
			elems = append(elems, buttonRow(btns...))
		}
	}
	return elems
}

func taskButtonLabel(prefix string, tk OriginTaskRef, single bool) string {
	if single {
		return prefix
	}
	label := strings.TrimSpace(oneLine(tk.Title, 18))
	if label == "" {
		label = tk.ID
	}
	return prefix + " " + label
}

func sanitizeCardNoteName(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "<", "", ">", "", "`", "", "[", "", "]", "").Replace(strings.TrimSpace(s))
	s = strings.TrimSpace(s)
	if rs := []rune(s); len(rs) > 48 {
		s = strings.TrimSpace(string(rs[:48])) + "…"
	}
	return s
}

func formatOriginTaskNoteItem(id, actorName string) string {
	if actor := sanitizeCardNoteName(actorName); actor != "" {
		return fmt.Sprintf("`%s` (%s: %s)", id, tr("Operator"), actor)
	}
	return "`" + id + "`"
}

// resolveDispatchedTaskControls 按某轮执行派出的托管子任务最新状态决定派单受理卡的头部配色与底部「停止 / 重试」按钮。
func resolveDispatchedTaskControls(botID, execID string, tasks []OriginTaskRef) (template, label, statusNote string, actionElems []any, active bool) {
	if len(tasks) == 0 {
		return "", "", "", nil, false
	}
	archived := false
	var current []OriginTaskRef
	for _, tk := range tasks {
		if tk.Archived {
			archived = true
		}
		if !tk.Retried {
			current = append(current, tk)
		}
	}
	if len(current) == 0 {
		current = tasks[len(tasks)-1:]
	}
	var running, retryable []OriginTaskRef
	hasFailed := false
	for _, tk := range current {
		switch tk.Status {
		case store.TaskRunning:
			running = append(running, tk)
		case store.TaskStopped:
			retryable = append(retryable, tk)
		case store.TaskFailed, store.TaskExited, store.TaskLost:
			retryable = append(retryable, tk)
			hasFailed = true
		}
	}
	if len(running) > 0 {
		btns := make([]map[string]any, 0, len(running))
		for _, tk := range running {
			btns = append(btns, cbButton(taskButtonLabel(tr("Stop"), tk, len(current) == 1), "danger", map[string]any{
				"action": "task_stop",
				"botId":  botID,
				"execId": execID,
				"taskId": tk.ID,
			}))
		}
		note := ""
		if len(tasks) > len(current) {
			var ids []string
			for _, tk := range running {
				if tk.RetryOf != "" {
					ids = append(ids, formatOriginTaskNoteItem(tk.ID, tk.RetriedByName))
				}
			}
			// 兼容未填充 RetryOf 的旧桩/历史记录：当仅剩单条在途任务且发生过重试时仍给出提示
			if len(ids) == 0 && len(running) == 1 && len(current) == 1 {
				ids = append(ids, formatOriginTaskNoteItem(running[0].ID, running[0].RetriedByName))
			}
			if len(ids) > 0 {
				note = fmt.Sprintf("%s: %s", tr("Retried subtask"), strings.Join(ids, ", "))
			}
		}
		return "blue", tr("Running"), note, []any{buttonRow(btns...)}, true
	}
	if archived {
		return "grey", tr("Stopped"), "", nil, true
	}
	if len(retryable) > 0 {
		tmpl := "grey"
		lbl := tr("Stopped")
		if hasFailed {
			tmpl = "red"
			lbl = tr("Failed")
		}
		btns := make([]map[string]any, 0, len(retryable))
		var stoppedItems, failedItems []string
		for _, tk := range retryable {
			btns = append(btns, cbButton(taskButtonLabel(tr("Retry"), tk, len(current) == 1), "primary_filled", map[string]any{
				"action": "task_retry",
				"botId":  botID,
				"execId": execID,
				"taskId": tk.ID,
			}))
			if tk.Status == store.TaskStopped {
				stoppedItems = append(stoppedItems, formatOriginTaskNoteItem(tk.ID, tk.StoppedByName))
			} else {
				failedItems = append(failedItems, "`"+tk.ID+"`")
			}
		}
		var noteParts []string
		if len(failedItems) > 0 {
			noteParts = append(noteParts, fmt.Sprintf("%s: %s", tr("Failed subtask"), strings.Join(failedItems, ", ")))
		}
		if len(stoppedItems) > 0 {
			noteParts = append(noteParts, fmt.Sprintf("%s: %s", tr("Stopped subtask"), strings.Join(stoppedItems, ", ")))
		}
		return tmpl, lbl, strings.Join(noteParts, " · "), []any{buttonRow(btns...)}, true
	}
	return "", "", "", nil, false
}

// BuildRunningTasksCard 生成 `/tasks` 在途后台子任务卡片，并为每条在途任务提供独立「停止」按钮。
func BuildRunningTasksCard(botID, botName, chatID string, tasks []RunningTaskRef) string {
	title := botName + " — " + tr("Running subtasks")
	if len(tasks) == 0 {
		return BuildNoticeCard(title, "grey", tr("No running background subtasks."))
	}
	lines := make([]string, 0, len(tasks))
	btns := make([]map[string]any, 0, len(tasks))
	for i, tk := range tasks {
		elapsed := ""
		if !tk.CreatedAt.IsZero() {
			elapsed = FormatDuration(time.Since(tk.CreatedAt))
		}
		tTitle := strings.ReplaceAll(oneLine(tk.Title, 60), "`", "'")
		if tTitle == "" {
			tTitle = tk.ID
		}
		meta := FormatModelLabel(tk.Agent, tk.Model, "")
		parts := []string{fmt.Sprintf("%d. `%s` **%s**", i+1, tk.ID, tTitle)}
		if meta != "" {
			parts = append(parts, meta)
		}
		if elapsed != "" {
			parts = append(parts, elapsed)
		}
		lines = append(lines, strings.Join(parts, " · "))
		btnText := tr("Stop")
		if len(tasks) > 1 {
			short := strings.TrimSpace(oneLine(tk.Title, 18))
			if short == "" {
				short = tk.ID
			}
			btnText = tr("Stop") + " " + short
		}
		btns = append(btns, cbButton(btnText, "danger", map[string]any{
			"action":    "task_stop",
			"botId":     botID,
			"taskId":    tk.ID,
			"chatId":    chatID,
			"fromTasks": "1",
		}))
	}
	elems := []any{
		mdElement(strings.Join(lines, "\n")),
		buttonRow(btns...),
	}
	return card20(title, "blue", elems)
}

// PermissionCardInput 承载审批卡片所需的全部来源、拦截段与按钮控制信息。
type PermissionCardInput struct {
	BotID            string
	BotName          string
	AgentName        string
	WSLabel          string
	WorkDir          string
	OriginChatName   string
	Trust            string
	PermID           string
	Tool             string
	Summary          string
	BlockedSegments  []string
	RuleLabel        string
	AllowRound       bool
	ResolvedBehavior string
	ResolvedSource   string
}

// BuildPermissionCardWithContext 在审批卡上补充执行目录与明确授权范围说明（单次 / 本会话同类 / 拒绝），并在已决态回显决策来源。
func BuildPermissionCardWithContext(botID, botName, agentName, wsLabel, workDir, permID, tool, summary, ruleLabel, resolvedBehavior, resolvedSource string) string {
	return BuildPermissionCardV2(PermissionCardInput{
		BotID:            botID,
		BotName:          botName,
		AgentName:        agentName,
		WSLabel:          wsLabel,
		WorkDir:          workDir,
		PermID:           permID,
		Tool:             tool,
		Summary:          summary,
		RuleLabel:        ruleLabel,
		ResolvedBehavior: resolvedBehavior,
		ResolvedSource:   resolvedSource,
	})
}

// BuildPermissionCardV2 生成增强审批卡：展示来源会话、外部触发标识、未过白名单的具体触发段及仅主人可用的「本轮允许」按钮。
func BuildPermissionCardV2(in PermissionCardInput) string {
	var lines []string
	if origin := strings.TrimSpace(in.OriginChatName); origin != "" {
		src := origin
		if strings.EqualFold(strings.TrimSpace(in.Trust), store.TrustExternal) {
			src += " · " + tr("External caller")
		}
		lines = append(lines, fmt.Sprintf("**%s**: %s", tr("Source"), src))
	} else if strings.EqualFold(strings.TrimSpace(in.Trust), store.TrustExternal) {
		lines = append(lines, fmt.Sprintf("**%s**: %s", tr("Source"), tr("External caller")))
	}
	if in.Tool != "" {
		lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Tool"), in.Tool))
	}
	if dir := strings.TrimSpace(in.WorkDir); dir != "" {
		lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Directory"), dir))
	} else if strings.TrimSpace(in.WSLabel) != "" {
		lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Workspace"), strings.TrimSpace(in.WSLabel)))
	}
	if len(in.BlockedSegments) > 0 {
		shown := make([]string, 0, len(in.BlockedSegments))
		for _, seg := range in.BlockedSegments {
			if s := strings.TrimSpace(seg); s != "" {
				shown = append(shown, "`"+oneLine(s, 140)+"`")
			}
		}
		if len(shown) > 0 {
			lines = append(lines, fmt.Sprintf("**%s**: %s", tr("Blocked segment"), strings.Join(shown, " ; ")))
		}
	}
	if in.Summary != "" {
		lines = append(lines, fmt.Sprintf("```\n%s\n```", in.Summary))
	}
	if in.ResolvedBehavior == "" && in.ResolvedSource == "" {
		if in.RuleLabel != "" {
			lines = append(lines, fmt.Sprintf("<font color='grey'>%s: `%s` · %s</font>", tr("Session scope"), in.RuleLabel, tr("Only the Posse owner can approve or deny. Expires in 3 minutes.")))
		} else {
			lines = append(lines, "<font color='grey'>"+tr("Only the Posse owner can approve or deny. Expires in 3 minutes.")+"</font>")
		}
		btns := []map[string]any{
			cbButton(tr("Allow once"), "primary_filled", map[string]any{
				"action": "perm_allow",
				"botId":  in.BotID,
				"permId": in.PermID,
			}),
		}
		if in.AllowRound {
			btns = append(btns, cbButton(tr("Allow for round"), "primary", map[string]any{
				"action": "perm_allow_round",
				"botId":  in.BotID,
				"permId": in.PermID,
			}))
		}
		if in.RuleLabel != "" {
			btns = append(btns, cbButton(tr("Allow similar (session)"), "default", map[string]any{
				"action": "perm_allow_session",
				"botId":  in.BotID,
				"permId": in.PermID,
			}))
		}
		btns = append(btns, cbButton(tr("Deny"), "danger", map[string]any{
			"action": "perm_deny",
			"botId":  in.BotID,
			"permId": in.PermID,
		}))
		elems := []any{
			mdElement(strings.Join(lines, "\n")),
			buttonRow(btns...),
		}
		return card20(cardTitle(in.BotName, in.AgentName, in.WSLabel, tr("Permission required")), "orange", elems)
	}
	template := "grey"
	status := tr("Timed out (returned to terminal)")
	sessionScoped := strings.HasSuffix(in.ResolvedSource, ":session")
	roundScoped := strings.HasSuffix(in.ResolvedSource, ":round")
	cleanSource := strings.TrimSuffix(strings.TrimSuffix(in.ResolvedSource, ":session"), ":round")
	switch in.ResolvedBehavior {
	case "allow":
		template = "green"
		if roundScoped {
			status = tr("Allowed for round")
		} else if sessionScoped {
			status = tr("Allowed for session")
		} else {
			status = tr("Allowed")
		}
	case "deny":
		template = "red"
		if cleanSource == "timeout" {
			status = tr("Timed out (denied)")
		} else if cleanSource == "cancelled" {
			status = tr("Cancelled")
		} else {
			status = tr("Denied")
		}
	default:
		if in.ResolvedSource == "desktop" {
			status = tr("Handled in desktop terminal")
		}
	}
	if cleanSource != "" && cleanSource != "timeout" && cleanSource != "cancelled" && (in.ResolvedBehavior == "allow" || in.ResolvedBehavior == "deny") {
		status += " (" + cleanSource + ")"
	}
	if sessionScoped && in.RuleLabel != "" {
		lines = append(lines, fmt.Sprintf("**%s** · `%s`", status, in.RuleLabel))
	} else {
		lines = append(lines, "**"+status+"**")
	}
	return card20(cardTitle(in.BotName, in.AgentName, in.WSLabel, status), template, []any{mdElement(strings.Join(lines, "\n"))})
}

// shouldStackChoices 判断单选选项是否应改为纵向全宽按钮：
// 选项超过 3 个、任一项较长或总宽度在窄屏飞书卡片里会溢出时纵向排布，避免截断和横向滚动。
func shouldStackChoices(choices []string) bool {
	if len(choices) > 3 {
		return true
	}
	total := 0
	for _, ch := range choices {
		w := displayWidth(ch)
		if w > 16 {
			return true
		}
		total += w
	}
	return total > 30
}

func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r <= 0x7f {
			w++
		} else {
			w += 2
		}
	}
	return w
}

// BuildQuestionCard 生成 Agent 提问卡片（支持单选自适应横/纵按钮、多选复选表单与自由文本输入，已回答时刷新为已答态）。
func BuildQuestionCard(botID, botName, agentName, questionID, question string, choices []string, multi bool, answeredBody string) string {
	elems := []any{mdElement(strings.TrimSpace(question))}
	if answeredBody != "" {
		if strings.Contains(answeredBody, "\n") {
			elems = append(elems, mdElement("**"+tr("Answered")+":**\n"+answeredBody))
		} else {
			elems = append(elems, mdElement("**"+tr("Answered")+":** "+answeredBody))
		}
		return card20(cardTitle(botName, agentName, "", tr("Answered")), "green", elems)
	}
	if multi && len(choices) > 0 {
		formElems := make([]any, 0, len(choices)+2)
		for i, ch := range choices {
			formElems = append(formElems, map[string]any{
				"tag":     "checker",
				"name":    fmt.Sprintf("choice_%d", i),
				"checked": false,
				"text": map[string]any{
					"tag":     "plain_text",
					"content": oneLine(ch, store.MaxChoiceLen),
				},
				"checked_style": map[string]any{
					"show_strikethrough": false,
				},
			})
		}
		formElems = append(formElems,
			map[string]any{
				"tag":         "input",
				"name":        "answer_text",
				"width":       "fill",
				"required":    false,
				"placeholder": map[string]any{"tag": "plain_text", "content": tr("Add a note or another answer (optional)…")},
			},
			map[string]any{
				"tag":              "button",
				"name":             "submit_answer",
				"form_action_type": "submit",
				"type":             "primary_filled",
				"size":             "small",
				"width":            "fill",
				"text":             map[string]any{"tag": "plain_text", "content": tr("Submit answer")},
			},
		)
		elems = append(elems, map[string]any{
			"tag":      "form",
			"name":     "answer_form_" + safeFormName(questionID),
			"elements": formElems,
		})
		return card20(cardTitle(botName, agentName, "", tr("Question")), "orange", elems)
	}
	if len(choices) > 0 {
		stacked := shouldStackChoices(choices)
		if stacked {
			for _, ch := range choices {
				btn := cbButton(oneLine(ch, store.MaxChoiceLen), "default", map[string]any{
					"action":     "answer_choice",
					"botId":      botID,
					"questionId": questionID,
					"choice":     ch,
				})
				btn["width"] = "fill"
				elems = append(elems, btn)
			}
		} else {
			btns := make([]map[string]any, 0, len(choices))
			for i, ch := range choices {
				typ := "default"
				if i == 0 && len(choices) <= 2 {
					typ = "primary_filled"
				}
				btns = append(btns, cbButton(oneLine(ch, store.MaxChoiceLen), typ, map[string]any{
					"action":     "answer_choice",
					"botId":      botID,
					"questionId": questionID,
					"choice":     ch,
				}))
			}
			elems = append(elems, buttonRow(btns...))
		}
	}
	// 提供自定义回答表单，方便选项之外补充说明
	elems = append(elems, map[string]any{
		"tag":  "form",
		"name": "answer_form_" + safeFormName(questionID),
		"elements": []any{
			map[string]any{
				"tag":         "input",
				"name":        "answer_text",
				"width":       "fill",
				"required":    true,
				"placeholder": map[string]any{"tag": "plain_text", "content": tr("Type another answer…")},
			},
			map[string]any{
				"tag":              "button",
				"name":             "submit_answer",
				"form_action_type": "submit",
				"type":             "default",
				"size":             "small",
				"text":             map[string]any{"tag": "plain_text", "content": tr("Submit answer")},
			},
		},
	})
	return card20(cardTitle(botName, agentName, "", tr("Question")), "orange", elems)
}

// BuildNoticeCard 生成通用提示/状态/帮助卡片。
func BuildNoticeCard(title, template, body string) string {
	return card20(title, template, []any{mdElement(body)})
}

// BuildTestVerifyCard 生成 Bot 详情页验收测试卡；主人点击按钮后网关验证 card.action.trigger 并回刷绿卡。
func BuildTestVerifyCard(botID, botName string, verified bool) string {
	title := cardTitle(botName, "", "", tr("Callback Verification"))
	if verified {
		return card20(title, "green", []any{
			mdElement(tr("Card callback verified. Approval and stop buttons are ready.")),
		})
	}
	elems := []any{
		mdElement(tr("Click the button below to verify `card.action.trigger` callback delivery for this Feishu bot.")),
		buttonRow(cbButton(tr("Verify Callback"), "primary_filled", map[string]any{
			"action": "setup_test_verify",
			"botId":  botID,
		})),
	}
	return card20(title, "blue", elems)
}

// BuildAgentPickerCard 生成 `/agent` 切换按钮卡片。
func BuildAgentPickerCard(botID, botName, chatID, current string, agents []string) string {
	elems := []any{mdElement(fmt.Sprintf("**%s**: `%s`", tr("Current agent"), current))}
	if len(agents) > 0 {
		btns := make([]map[string]any, 0, len(agents))
		for _, a := range agents {
			typ := "default"
			if a == current {
				typ = "primary_filled"
			}
			btns = append(btns, cbButton(a, typ, map[string]any{
				"action": "switch_agent",
				"botId":  botID,
				"chatId": chatID,
				"agent":  a,
			}))
		}
		elems = append(elems, buttonRow(btns...))
	}
	return card20(cardTitle(botName, "", "", tr("Switch Agent")), "blue", elems)
}

// WorkspaceRef 是给 `/ws` 卡片展示的精简工作区项。
type WorkspaceRef struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Path  string `json:"path"`
}

// BuildWorkspacePickerCard 生成 `/ws` 切换按钮卡片。
func BuildWorkspacePickerCard(botID, botName, chatID, currentID string, workspaces []WorkspaceRef) string {
	curLabel := currentID
	for _, w := range workspaces {
		if w.ID == currentID {
			curLabel = w.Label
			break
		}
	}
	elems := []any{mdElement(fmt.Sprintf("**%s**: `%s`", tr("Current workspace"), curLabel))}
	limit := min(len(workspaces), 12)
	if limit > 0 {
		btns := make([]map[string]any, 0, limit)
		for _, w := range workspaces[:limit] {
			typ := "default"
			if w.ID == currentID {
				typ = "primary_filled"
			}
			btns = append(btns, cbButton(oneLine(w.Label, 40), typ, map[string]any{
				"action":      "switch_ws",
				"botId":       botID,
				"chatId":      chatID,
				"workspaceId": w.ID,
			}))
		}
		elems = append(elems, buttonRow(btns...))
	}
	return card20(cardTitle(botName, "", "", tr("Switch Workspace")), "blue", elems)
}

// BotRef 是给 `/bot` 选择卡片展示的精简全局机器人项。
type BotRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ModelRef 是给 `/model` 选择卡片与参数解析使用的模型项。
type ModelRef struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
	Default       bool     `json:"default,omitempty"`
}

func appendButtonRows(elems []any, buttons []map[string]any, perRow int) []any {
	if perRow <= 0 {
		perRow = 3
	}
	for i := 0; i < len(buttons); i += perRow {
		end := min(i+perRow, len(buttons))
		elems = append(elems, buttonRow(buttons[i:end]...))
	}
	return elems
}

// BuildBotPickerCard 生成 `/bot` 全局机器人一键切换卡片（含恢复应用默认选项）。
// currentBotID 为群级覆写目标（空表示继承应用默认），inheritedBotID 为应用级默认全局机器人 ID（用于回显实际生效名称）。
func BuildBotPickerCard(botID, botName, chatID, currentBotID, inheritedBotID string, bots []BotRef) string {
	findName := func(id string) string {
		for _, b := range bots {
			if b.ID == id && id != "" {
				return b.Name
			}
		}
		return ""
	}
	curLabel := tr("Inherited")
	if currentBotID != "" {
		if name := findName(currentBotID); name != "" {
			curLabel = name
		} else {
			curLabel = currentBotID
		}
	} else if inheritedBotID != "" {
		if name := findName(inheritedBotID); name != "" {
			curLabel = fmt.Sprintf("%s (%s)", tr("Inherited"), name)
		}
	}
	elems := []any{mdElement(fmt.Sprintf("**%s**: `%s`", tr("Current bot"), curLabel))}
	const maxShown = 12
	limit := min(len(bots), maxShown)
	btns := make([]map[string]any, 0, limit+1)
	for _, b := range bots[:limit] {
		typ := "default"
		if b.ID == currentBotID && currentBotID != "" {
			typ = "primary_filled"
		}
		btns = append(btns, cbButton(oneLine(b.Name, 36), typ, map[string]any{
			"action":      "switch_bot",
			"botId":       botID,
			"chatId":      chatID,
			"targetBotId": b.ID,
		}))
	}
	inheritTyp := "default"
	if currentBotID == "" {
		inheritTyp = "primary_filled"
	}
	btns = append(btns, cbButton(tr("Use app default"), inheritTyp, map[string]any{
		"action":      "switch_bot",
		"botId":       botID,
		"chatId":      chatID,
		"targetBotId": "",
	}))
	elems = appendButtonRows(elems, btns, 3)
	if len(bots) > maxShown {
		elems = append(elems, mdElement("<font color='grey'>"+tr("More bots available; use `/bot <name>` to switch.")+"</font>"))
	}
	return card20(cardTitle(botName, "", "", tr("Switch Bot")), "blue", elems)
}

// BuildModelPickerCard 生成 `/model` 模型与思考档位快捷切换卡片。
func BuildModelPickerCard(botID, botName, chatID, agentName, currentModel, currentEffort string, models []ModelRef) string {
	curModelLabel := tr("Agent default")
	if strings.TrimSpace(currentModel) != "" {
		curModelLabel = FormatModelLabel("", currentModel, currentEffort)
	} else if strings.TrimSpace(currentEffort) != "" {
		curModelLabel = fmt.Sprintf("%s (%s)", tr("Agent default"), currentEffort)
	}
	head := fmt.Sprintf("**%s**: `%s`\n**%s**: `%s`", tr("Agent"), agentName, tr("Current model"), curModelLabel)
	elems := []any{mdElement(head)}

	const maxModels = 10
	limit := min(len(models), maxModels)
	if limit > 0 {
		btns := make([]map[string]any, 0, limit+1)
		for _, m := range models[:limit] {
			typ := "default"
			if currentModel != "" && strings.EqualFold(m.ID, currentModel) {
				typ = "primary_filled"
			}
			label := strings.TrimSpace(m.Label)
			if label == "" {
				label = m.ID
			}
			btns = append(btns, cbButton(oneLine(label, 36), typ, map[string]any{
				"action": "switch_model",
				"botId":  botID,
				"chatId": chatID,
				"model":  m.ID,
			}))
		}
		defTyp := "default"
		if strings.TrimSpace(currentModel) == "" {
			defTyp = "primary_filled"
		}
		btns = append(btns, cbButton(tr("Default model"), defTyp, map[string]any{
			"action": "switch_model",
			"botId":  botID,
			"chatId": chatID,
			"model":  "",
		}))
		elems = appendButtonRows(elems, btns, 3)
	} else {
		elems = append(elems, mdElement("<font color='grey'>"+tr("No models available for this agent.")+"</font>"))
	}

	// 找到当前模型（或默认模型）支持的思考档位列表
	var efforts []string
	for _, m := range models {
		if currentModel != "" && strings.EqualFold(m.ID, currentModel) {
			efforts = m.Efforts
			break
		}
	}
	if len(efforts) == 0 && currentModel == "" {
		for _, m := range models {
			if m.Default && len(m.Efforts) > 0 {
				efforts = m.Efforts
				break
			}
		}
	}
	if len(efforts) > 0 {
		elems = append(elems, mdElement(fmt.Sprintf("**%s**", tr("Effort"))))
		ebtns := make([]map[string]any, 0, len(efforts)+1)
		for _, ef := range efforts {
			typ := "default"
			if strings.EqualFold(ef, currentEffort) && currentEffort != "" {
				typ = "primary_filled"
			}
			ebtns = append(ebtns, cbButton(ef, typ, map[string]any{
				"action": "switch_effort",
				"botId":  botID,
				"chatId": chatID,
				"effort": ef,
			}))
		}
		defEfTyp := "default"
		if strings.TrimSpace(currentEffort) == "" {
			defEfTyp = "primary_filled"
		}
		ebtns = append(ebtns, cbButton(tr("Default effort"), defEfTyp, map[string]any{
			"action": "switch_effort",
			"botId":  botID,
			"chatId": chatID,
			"effort": "",
		}))
		elems = appendButtonRows(elems, ebtns, 4)
	}
	return card20(cardTitle(botName, "", "", tr("Switch Model")), "blue", elems)
}

// BuildStagedAttachmentsCard 生成单聊纯附件暂存提示卡，等待用户补充指令或点击立即发送。
func BuildStagedAttachmentsCard(botID, botName, batchID string, labels []string) string {
	lines := []string{
		fmt.Sprintf("**%d %s**", len(labels), tr("attachment(s) staged")),
	}
	const maxShown = 5
	for i, name := range labels {
		if i >= maxShown {
			lines = append(lines, "- …")
			break
		}
		safe := strings.ReplaceAll(oneLine(name, 80), "`", "'")
		lines = append(lines, fmt.Sprintf("- `%s`", safe))
	}
	lines = append(lines, tr("Send your instruction next (or reply to the file) to run together."))
	elems := []any{
		mdElement(strings.Join(lines, "\n")),
		buttonRow(
			cbButton(tr("Send now"), "primary_filled", map[string]any{
				"action":  "staged_send",
				"botId":   botID,
				"batchId": batchID,
			}),
			cbButton(tr("Cancel"), "default", map[string]any{
				"action":  "staged_cancel",
				"botId":   botID,
				"batchId": batchID,
			}),
		),
	}
	return card20(cardTitle(botName, "", "", tr("Attachments staged")), "wathet", elems)
}

// BuildStagedAttachmentsClosedCard 将暂存提示卡收拢为已提交/已取消/已过期的灰色状态卡。
func BuildStagedAttachmentsClosedCard(botName, status string, count int) string {
	label := tr("Submitted")
	body := fmt.Sprintf("%d %s", count, tr("attachment(s) submitted with your message."))
	switch status {
	case "cancelled":
		label = tr("Cancelled")
		body = tr("Staged attachments cleared.")
	case "expired":
		label = tr("Expired")
		body = tr("Staged attachments expired.")
	}
	return card20(cardTitle(botName, "", "", label), "grey", []any{
		mdElement(body),
	})
}

func oneLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && (s[maxBytes]&0xc0) == 0x80 {
		maxBytes--
	}
	return s[:maxBytes]
}

func safeFormName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "q"
	}
	return b.String()
}
