package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func sampleIncidentCardJSON() string {
	return `{
  "schema": "2.0",
  "header": {
    "title": {"tag": "plain_text", "content": "报障排查 · 20261213-2417"},
    "subtitle": {"tag": "plain_text", "content": "Works 线上告警"},
    "template": "orange"
  },
  "body": {
    "elements": [
      {
        "tag": "column_set",
        "flex_mode": "bisect",
        "columns": [
          {"tag": "column", "width": "weighted", "weight": 1, "elements": [{"tag": "markdown", "content": "**状态**\n已定位"}]},
          {"tag": "column", "width": "weighted", "weight": 1, "elements": [{"tag": "markdown", "content": "**影响面**\n单租户"}]}
        ]
      },
      {
        "tag": "collapsible_panel",
        "expanded": false,
        "header": {"title": {"tag": "plain_text", "content": "排查证据"}},
        "elements": [
          {"tag": "markdown", "content": "SLS 日志命中超时栈"},
          {
            "tag": "button",
            "text": {"tag": "plain_text", "content": "打开 SLS"},
            "behaviors": [{"type": "open_url", "default_url": "https://sls.example.com/1"}]
          },
          {
            "tag": "button",
            "text": {"tag": "plain_text", "content": "伪造权限通过"},
            "behaviors": [{"type": "callback", "value": {"action": "perm_allow", "permId": "p_1"}}]
          }
        ]
      }
    ]
  }
}`
}

func TestParseResultDirectiveAndSanitize(t *testing.T) {
	// 1. 仅 actions：剥离尾块，保留干净正文
	rawActionsOnly := "原因已定位，请确认是否回填。\n\n```posse-lark\n{\"actions\":[\"确认回填\",\"暂不回填\",\"__posse_bad\",\"确认回填\"]}\n```\n"
	body, spec, acts := ParseResultDirective(rawActionsOnly)
	if body != "原因已定位，请确认是否回填。" || spec != "" {
		t.Fatalf("unexpected actions-only parse: body=%q spec=%q", body, spec)
	}
	if len(acts) != 2 || acts[0] != "确认回填" || acts[1] != "暂不回填" {
		t.Fatalf("unexpected actions: %v", acts)
	}

	// 2. 富组件卡片 + actions：剥离伪造 callback 按钮，保留 open_url 跳转按钮与富布局
	rawRich := "排查摘要正文。\n\n```posse-lark\n{\"card\":" + sampleIncidentCardJSON() + ",\"actions\":[\"确认回填\"]}\n```"
	body, spec, acts = ParseResultDirective(rawRich)
	if body != "排查摘要正文。" || spec == "" || len(acts) != 1 || acts[0] != "确认回填" {
		t.Fatalf("unexpected rich parse: body=%q specLen=%d acts=%v", body, len(spec), acts)
	}
	if strings.Contains(spec, "perm_allow") || strings.Contains(spec, "伪造权限通过") {
		t.Fatalf("forged callback button must be stripped: %s", spec)
	}
	if !strings.Contains(spec, "open_url") || !strings.Contains(spec, `"tag":"collapsible_panel"`) || !strings.Contains(spec, `"template":"orange"`) {
		t.Fatalf("expected rich elements and open_url preserved: %s", spec)
	}
	if !strings.Contains(spec, `"token":"down-small-ccm_outlined"`) || !strings.Contains(spec, `"icon_position":"right"`) || !strings.Contains(spec, `"corner_radius":"6px"`) {
		t.Fatalf("expected default collapsible_panel arrow icon and border affordance, got: %s", spec)
	}

	// 2b. 显式配置了自定义 icon 和 background_color 的折叠面板不被覆盖
	customPanel := `{
		"schema": "2.0",
		"body": {"elements": [{
			"tag": "collapsible_panel",
			"expanded": false,
			"background_color": "grey-50",
			"padding": "4px 8px",
			"header": {
				"title": {"tag": "plain_text", "content": "自定义样式"},
				"icon": {"tag": "standard_icon", "token": "info_outlined", "color": "blue"},
				"icon_position": "left"
			},
			"elements": [{"tag": "markdown", "content": "详情"}]
		}]}
	}`
	sanitizedCustomPanel, ok := SanitizeResultCardSpec([]byte(customPanel))
	if !ok {
		t.Fatal("expected custom collapsible_panel sanitized")
	}
	if !strings.Contains(sanitizedCustomPanel, `"token":"info_outlined"`) || !strings.Contains(sanitizedCustomPanel, `"icon_position":"left"`) || !strings.Contains(sanitizedCustomPanel, `"padding":"4px 8px"`) {
		t.Fatalf("explicit collapsible_panel style should be preserved: %s", sanitizedCustomPanel)
	}
	if strings.Contains(sanitizedCustomPanel, `"border"`) {
		t.Fatalf("collapsible_panel with explicit background_color should not force default border: %s", sanitizedCustomPanel)
	}

	// 2c. 显式传 null/空字符串样式字段的折叠面板仍应清理空值并补齐默认箭头与边框
	nullPanel := `{
		"schema": "2.0",
		"body": {"elements": [{
			"tag": "collapsible_panel",
			"expanded": false,
			"border": null,
			"background_color": "",
			"padding": "",
			"header": {
				"title": {"tag": "plain_text", "content": "空样式"},
				"icon": null,
				"icon_position": ""
			},
			"elements": [{"tag": "markdown", "content": "详情"}]
		}]}
	}`
	sanitizedNullPanel, ok := SanitizeResultCardSpec([]byte(nullPanel))
	if !ok {
		t.Fatal("expected null-styled collapsible_panel sanitized")
	}
	if !strings.Contains(sanitizedNullPanel, `"token":"down-small-ccm_outlined"`) || !strings.Contains(sanitizedNullPanel, `"corner_radius":"6px"`) || !strings.Contains(sanitizedNullPanel, `"padding":"8px 12px 8px 12px"`) {
		t.Fatalf("null/empty collapsible_panel fields should be replaced with safe defaults: %s", sanitizedNullPanel)
	}
	if strings.Contains(sanitizedNullPanel, `"background_color"`) || strings.Contains(sanitizedNullPanel, `:null`) {
		t.Fatalf("null/empty background_color or null fields must not leak: %s", sanitizedNullPanel)
	}

	// 3. 仅有卡片块无块外正文：自动合成桌面/手机端可读文本兜底
	rawCardOnly := "```posse-lark\n" + sampleIncidentCardJSON() + "\n```"
	body, spec, _ = ParseResultDirective(rawCardOnly)
	if spec == "" || !strings.Contains(body, "报障排查 · 20261213-2417") || !strings.Contains(body, "SLS 日志命中超时栈") {
		t.Fatalf("expected fallback text extracted from card-only directive, got body=%q specLen=%d", body, len(spec))
	}

	// 4. 非法 JSON 与文中的示例块：原样返回，不破坏正文
	rawBad := "正常回复\n\n```posse-lark\n{not-json}\n```"
	if gotBody, gotSpec, gotActs := ParseResultDirective(rawBad); gotBody != rawBad || gotSpec != "" || len(gotActs) != 0 {
		t.Fatalf("invalid json must leave reply untouched: body=%q spec=%q acts=%v", gotBody, gotSpec, gotActs)
	}
	rawMid := "用法示例：\n```posse-lark\n{\"actions\":[\"确认\"]}\n```\n上面是示例。"
	if gotBody, gotSpec, gotActs := ParseResultDirective(rawMid); gotBody != rawMid || gotSpec != "" || len(gotActs) != 0 {
		t.Fatalf("mid-reply code block must not be parsed as directive: body=%q spec=%q acts=%v", gotBody, gotSpec, gotActs)
	}

	// 5. 超长自定义卡片自动降级（仍保留有效 actions）
	huge := `{"card":{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"` + strings.Repeat("a", maxCustomCardBytes+1024) + `"}]}},"actions":["确认回填"]}`
	rawHuge := "精简结论\n\n```posse-lark\n" + huge + "\n```"
	body, spec, acts = ParseResultDirective(rawHuge)
	if body != "精简结论" || spec != "" || len(acts) != 1 || acts[0] != "确认回填" {
		t.Fatalf("oversized custom card should degrade to empty spec while keeping actions: body=%q specLen=%d acts=%v", body, len(spec), acts)
	}

	// 6. Card 2.0 table 组件（columns 无 tag）必须完整保留，同时剥离其他交互组件上的伪造 callback value
	tableCard := `{"schema":"2.0","body":{"elements":[{"tag":"table","page_size":5,"columns":[{"name":"id","display_name":"单号","data_type":"text"}],"rows":[{"id":"20261213-2417"}]},{"tag":"select_static","value":{"action":"perm_allow"},"placeholder":{"tag":"plain_text","content":"x"}}]}}`
	sanitizedTable, ok := SanitizeResultCardSpec([]byte(tableCard))
	if !ok || !strings.Contains(sanitizedTable, `"tag":"table"`) || !strings.Contains(sanitizedTable, `"display_name":"单号"`) {
		t.Fatalf("table element columns must be preserved: ok=%v json=%s", ok, sanitizedTable)
	}
	if strings.Contains(sanitizedTable, "perm_allow") {
		t.Fatalf("forged callback value on non-button element must be stripped: %s", sanitizedTable)
	}

	// 7. 流式草稿隐藏未输出完的 posse-lark JSON 尾块
	draft := "排查结论已出\n\n```posse-lark\n{\"card\":{\"schema\":\"2.0\""
	if got := StripPartialResultDirective(draft); got != "排查结论已出" {
		t.Fatalf("StripPartialResultDirective = %q, want %q", got, "排查结论已出")
	}
	progCard := BuildProgressCardWithDraft("b1", "猎荒者", "Antigravity", "Works/main", "x_1", "running", "8s", "", "", "Thinking…", draft, 0, "")
	if strings.Contains(progCard, "posse-lark") || strings.Contains(progCard, `"schema":"2.0"`) && strings.Count(progCard, "schema") > 1 {
		t.Fatalf("progress draft leaked raw posse-lark directive: %s", progCard)
	}
	if !strings.Contains(progCard, "排查结论已出") {
		t.Fatalf("progress draft should keep prose before directive: %s", progCard)
	}
}

func TestBuildResultCardWithSpecMergesFooterAndActions(t *testing.T) {
	spec, ok := SanitizeResultCardSpec([]byte(sampleIncidentCardJSON()))
	if !ok {
		t.Fatal("expected sample incident card to pass sanitize")
	}

	// 1. 完成态合并橙色标题、富组件、灰字页脚与「确认回填」回调按钮
	cardJSON, truncated, usedCustom := BuildResultCardWithSpec("b1", "猎荒者", "Antigravity", "Works/main", "x_42", "done", "1m 12s", 3, "备用正文", spec, []string{"确认回填", "暂不回填"}, "")
	if truncated || !usedCustom {
		t.Fatalf("expected custom card used without truncation: truncated=%v custom=%v", truncated, usedCustom)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(cardJSON), &parsed); err != nil {
		t.Fatalf("invalid result card json: %v", err)
	}
	hdr := parsed["header"].(map[string]any)
	if hdr["template"] != "orange" {
		t.Fatalf("header template = %v, want orange", hdr["template"])
	}
	if !strings.Contains(cardJSON, `"tag":"collapsible_panel"`) || !strings.Contains(cardJSON, "猎荒者 · Antigravity · Works/main · 1m 12s") || !strings.Contains(cardJSON, `"action":"result_action"`) || !strings.Contains(cardJSON, "确认回填") {
		t.Fatalf("custom result card missing expected rich/footer/action parts: %s", cardJSON)
	}

	// 2. 点击触发态保留橙色富卡片并收拢按钮
	actedJSON, _, usedCustomActed := BuildResultCardWithSpec("b1", "猎荒者", "Antigravity", "Works/main", "x_42", "done", "1m 12s", 3, "备用正文", spec, nil, "确认回填")
	if !usedCustomActed || !strings.Contains(actedJSON, `"template":"orange"`) || !strings.Contains(actedJSON, `"tag":"collapsible_panel"`) || strings.Contains(actedJSON, `"action":"result_action"`) || !strings.Contains(actedJSON, "确认回填") {
		t.Fatalf("acted custom card should preserve rich layout and collapse action buttons: %s", actedJSON)
	}

	// 3. 失败态忽略自定义骨架，保持红卡 + Retry
	failJSON, _, usedCustomFail := BuildResultCardWithSpec("b1", "猎荒者", "Antigravity", "Works/main", "x_42", "failed", "12s", 0, "执行失败", spec, []string{"确认回填"}, "")
	if usedCustomFail || !strings.Contains(failJSON, `"template":"red"`) || !strings.Contains(failJSON, `"action":"exec_retry"`) {
		t.Fatalf("failed outcome must ignore custom cardSpec: custom=%v json=%s", usedCustomFail, failJSON)
	}
}

func TestGatewayCustomResultCardActionPersistenceAndDegrade(t *testing.T) {
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "猎荒者", Profile: "bot-a", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerAllowlist,
		AllowedUsers:  []string{"ou_member"},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. 群消息触发进度卡 -> 终态原地刷新为自定义橙色富卡片 + 「确认回填」按钮（零双卡）
	fh.nextExecID = "x_rich1"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_q1", ChatID: "oc_grp1", ChatType: "group", RootID: "om_root1", ThreadID: "omt_1",
		SenderID: "ou_member", Content: "@猎荒者 排查 20261213-2417", Mentions: []MessageMention{{Name: "猎荒者"}},
	})
	sentBeforeFinish := len(fc.sent)
	spec, _ := SanitizeResultCardSpec([]byte(sampleIncidentCardJSON()))
	fh.mu.Lock()
	fh.replies = map[string]string{"x_rich1": "排查摘要正文。"}
	fh.mu.Unlock()

	gw.OnExecFinishedWithCard("self/d_oc_grp1", "x_rich1", "done", "排查摘要正文。", spec, "确认回填")
	if len(fc.sent) != sentBeforeFinish {
		t.Fatalf("expected in-place patch with zero duplicate cards, sent delta=%d", len(fc.sent)-sentBeforeFinish)
	}
	if len(fc.patched) == 0 {
		t.Fatal("expected progress card to be patched in place")
	}
	lastPatch := fc.patched[len(fc.patched)-1].cardJSON
	if !strings.Contains(lastPatch, `"template":"orange"`) || !strings.Contains(lastPatch, `"tag":"collapsible_panel"`) || !strings.Contains(lastPatch, `"action":"result_action"`) {
		t.Fatalf("in-place patched card missing custom rich layout or action button: %s", lastPatch)
	}
	stored, err := fh.GetCard("result", "x_rich1")
	if err != nil || stored.CardSpec == "" || len(stored.Actions) != 1 || stored.Actions[0] != "确认回填" {
		t.Fatalf("expected CardSpec and Actions persisted: err=%v card=%+v", err, stored)
	}

	// 2. 模拟 Daemon 重启后点击「确认回填」：收拢按钮后仍保持原橙色富卡片布局
	gw2 := NewGateway(t.TempDir(), fc, fh)
	gw2.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	fh.nextExecID = "x_followup"
	gw2.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_click_rich", ChatID: "oc_grp1", MessageID: stored.CardMsgID, OperatorID: "ou_member",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_rich1","idx":"0"}`,
	})
	closedPatch := fc.patched[len(fc.patched)-1].cardJSON
	if !strings.Contains(closedPatch, `"template":"orange"`) || !strings.Contains(closedPatch, `"tag":"collapsible_panel"`) || strings.Contains(closedPatch, `"action":"result_action"`) || !strings.Contains(closedPatch, "确认回填") {
		t.Fatalf("after clicking action button, rich card layout must stay intact with buttons collapsed: %s", closedPatch)
	}

	// 3. 飞书接口拒绝自定义卡片时，原地自动降级为标准 Markdown 卡片并保留「确认回填」按钮
	fh.nextExecID = "x_degrade"
	gw2.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_q2", ChatID: "oc_grp1", ChatType: "group", RootID: "om_root2", ThreadID: "omt_2",
		SenderID: "ou_member", Content: "@猎荒者 排查降级", Mentions: []MessageMention{{Name: "猎荒者"}},
	})
	fc.mu.Lock()
	fc.patchHook = func(_ context.Context, _, cardJSON string) error {
		if strings.Contains(cardJSON, `"tag":"collapsible_panel"`) {
			return errors.New("lark 230099 invalid element")
		}
		return nil
	}
	fc.mu.Unlock()
	gw2.OnExecFinishedWithCard("self/d_oc_grp1", "x_degrade", "done", "降级后的 Markdown 正文", spec, "确认回填")
	degradedPatch := fc.patched[len(fc.patched)-1].cardJSON
	if strings.Contains(degradedPatch, `"tag":"collapsible_panel"`) || !strings.Contains(degradedPatch, "降级后的 Markdown 正文") || !strings.Contains(degradedPatch, `"action":"result_action"`) {
		t.Fatalf("expected degraded standard markdown card with action button preserved: %s", degradedPatch)
	}
	degradedStored, _ := fh.GetCard("result", "x_degrade")
	if degradedStored.CardSpec != "" || len(degradedStored.Actions) != 1 {
		t.Fatalf("degraded card should clear CardSpec while keeping Actions: %+v", degradedStored)
	}
}

func TestBuildResultCardWithOptionsContextPct(t *testing.T) {
	spec, ok := SanitizeResultCardSpec([]byte(sampleIncidentCardJSON()))
	if !ok {
		t.Fatal("expected sample incident card to pass sanitize")
	}
	pct42 := 42
	pct0 := 0

	// 1. 自定义富卡片页脚携带上下文百分比
	richJSON, _, usedCustom := BuildResultCardWithOptions("b1", "猎荒者 · 马克", "Gemini Neon (High)", "Works/main", "x_ctx1", "done", "53s", 0, "正文", spec, nil, "", ResultCardOptions{ContextPct: &pct42})
	if !usedCustom {
		t.Fatal("expected custom card")
	}
	wantLabel := formatContextPct(&pct42)
	if !strings.Contains(richJSON, "猎荒者 · 马克 · Gemini Neon (High) · Works/main · 53s · "+wantLabel) {
		t.Fatalf("custom card footer missing context percent: %s", richJSON)
	}

	// 2. 普通结果卡片页脚携带上下文百分比，且 0% 正常显示
	plainJSON, _, usedCustomPlain := BuildResultCardWithOptions("b1", "猎荒者 · 马克", "Gemini Neon (High)", "Works/main", "x_ctx2", "done", "10s", 2, "结论完成", "", nil, "", ResultCardOptions{ContextPct: &pct0})
	if usedCustomPlain {
		t.Fatal("expected standard markdown card")
	}
	wantZero := formatContextPct(&pct0)
	if !strings.Contains(plainJSON, " · "+wantZero+`\u003c/font\u003e`) {
		t.Fatalf("standard card footer missing 0%% context percent: %s", plainJSON)
	}

	// 3. nil 时不渲染上下文片段
	nilJSON, _, _ := BuildResultCardWithOptions("b1", "猎荒者 · 马克", "Gemini Neon (High)", "Works/main", "x_ctx3", "done", "10s", 0, "结论完成", "", nil, "", ResultCardOptions{})
	if strings.Contains(nilJSON, `%\u003c/font\u003e`) {
		t.Fatalf("nil context percent must not appear in footer: %s", nilJSON)
	}

	// 4. 网关终态发卡与按钮收拢均透传 ExecSnap.ContextPct
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "猎荒者 · 马克", Profile: "bot-a", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerAllowlist,
		AllowedUsers:  []string{"ou_member"},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	fh.nextExecID = "x_gw_ctx"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_ctx_q", ChatID: "oc_grp_ctx", ChatType: "group",
		SenderID: "ou_member", Content: "@猎荒者 · 马克 查一下", Mentions: []MessageMention{{Name: "猎荒者 · 马克"}},
	})
	fh.mu.Lock()
	snap := fh.execSnaps["x_gw_ctx"]
	snap.ContextPct = &pct42
	fh.execSnaps["x_gw_ctx"] = snap
	fh.replies = map[string]string{"x_gw_ctx": "排查结论"}
	fh.mu.Unlock()

	gw.OnExecFinishedWithCard("self/d_oc_grp_ctx", "x_gw_ctx", "done", "排查结论", spec, "确认回填")
	lastPatch := fc.patched[len(fc.patched)-1].cardJSON
	if !strings.Contains(lastPatch, wantLabel) {
		t.Fatalf("OnExecFinishedWithCard missing context percent %q: %s", wantLabel, lastPatch)
	}
	stored, err := fh.GetCard("result", "x_gw_ctx")
	if err != nil {
		t.Fatalf("GetCard: %v", err)
	}
	fh.nextExecID = "x_gw_ctx_next"
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_ctx_click", ChatID: "oc_grp_ctx", MessageID: stored.CardMsgID, OperatorID: "ou_member",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_gw_ctx","idx":"0"}`,
	})
	closedPatch := fc.patched[len(fc.patched)-1].cardJSON
	if !strings.Contains(closedPatch, wantLabel) {
		t.Fatalf("patchResultCardClosed lost context percent %q: %s", wantLabel, closedPatch)
	}

	// 5. 富卡片被飞书接口拒绝降级为标准 Markdown 卡片时，终态发卡与收拢补丁仍保留上下文百分比
	fh.nextExecID = "x_gw_ctx_degrade"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_ctx_deg", ChatID: "oc_grp_ctx", ChatType: "group",
		SenderID: "ou_member", Content: "@猎荒者 · 马克 降级查一下", Mentions: []MessageMention{{Name: "猎荒者 · 马克"}},
	})
	fh.mu.Lock()
	snapDeg := fh.execSnaps["x_gw_ctx_degrade"]
	snapDeg.ContextPct = &pct42
	fh.execSnaps["x_gw_ctx_degrade"] = snapDeg
	fh.replies["x_gw_ctx_degrade"] = "降级排查结论"
	fh.mu.Unlock()
	fc.mu.Lock()
	fc.patchHook = func(_ context.Context, _, cardJSON string) error {
		if strings.Contains(cardJSON, `"tag":"collapsible_panel"`) {
			return errors.New("lark 230099 invalid element")
		}
		return nil
	}
	fc.mu.Unlock()
	gw.OnExecFinishedWithCard("self/d_oc_grp_ctx", "x_gw_ctx_degrade", "done", "降级排查结论", spec, "确认回填")
	degPatch := fc.patched[len(fc.patched)-1].cardJSON
	if strings.Contains(degPatch, `"tag":"collapsible_panel"`) || !strings.Contains(degPatch, wantLabel) {
		t.Fatalf("degraded result card missing context percent %q: %s", wantLabel, degPatch)
	}
	// 模拟已存 CardSpec 在收拢阶段被拒卡降级，验证 patchResultCardClosed 降级分支也保留上下文百分比
	storedDeg, err := fh.GetCard("result", "x_gw_ctx_degrade")
	if err != nil {
		t.Fatalf("GetCard degraded: %v", err)
	}
	storedDeg.CardSpec = spec
	_ = fh.SaveCard(storedDeg)
	fh.nextExecID = "x_gw_ctx_deg_next"
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_ctx_deg_click", ChatID: "oc_grp_ctx", MessageID: storedDeg.CardMsgID, OperatorID: "ou_member",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_gw_ctx_degrade","idx":"0"}`,
	})
	degClosedPatch := fc.patched[len(fc.patched)-1].cardJSON
	if strings.Contains(degClosedPatch, `"tag":"collapsible_panel"`) || !strings.Contains(degClosedPatch, wantLabel) {
		t.Fatalf("degraded patchResultCardClosed lost context percent %q: %s", wantLabel, degClosedPatch)
	}
}
