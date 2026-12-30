package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/history"
	"posse/internal/rpc"
)

func TestHistoryUntitledSessionRow(t *testing.T) {
	a := previewApp(t)
	s := history.Session{Agent: "codex", ID: "untitled-session", Title: "  "}
	tt := newTester(func() { a.sessionRow(s, nil, 0) }, 300, 100)
	if !tt.HasText(s.ID) {
		t.Fatal("untitled history row did not show its session ID")
	}
}

func TestHandoffText(t *testing.T) {
	got := handoffText(history.Session{ID: "abc", Cwd: "/work/shop"})
	if !strings.Contains(got, "session: abc") || !strings.Contains(got, "directory: /work/shop") || !strings.Contains(got, "posse history show abc") {
		t.Fatal(got)
	}
	if strings.Contains(handoffText(history.Session{ID: "abc"}), "directory:") {
		t.Fatal("empty directory was written")
	}
}

func TestHistoryResumeWorkspacePicker(t *testing.T) {
	a := previewApp(t)
	a.history.resumePicker = &historyResumePicker{request: a.request(), session: history.Session{ID: "agy"}}
	tt := newTester(a.build, 900, 600)
	tt.Frame()
	if !tt.HasText("选择工作区") || !tt.HasText(a.workspaceTitle(appL(), &a.workspaces[0])) {
		t.Fatalf("workspace picker not shown: %v", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.history.resumePicker != nil {
		t.Fatal("workspace picker stayed open after cancel")
	}
}

// 历史列表里上下键换选中：只走看得见的会话，折起来的分组跳过，到头不动。
func TestHistoryArrowKeys(t *testing.T) {
	a := previewApp(t)
	previewHistory(a, "")
	h := &a.history
	h.sel, h.detail = "", nil
	a.c = &client.Client{Socket: filepath.Join(t.TempDir(), "none.sock")} // 选中时取详情，连不上只报错
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	step := func(key ui.Key, want string) {
		t.Helper()
		tt.Key(0, key)
		tt.Frame()
		if h.sel != want {
			t.Fatalf("after %v: sel = %q, want %q", key, h.sel, want)
		}
	}
	// 焦点在搜索框里也管用
	if err := tt.Click("搜索会话"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	// 默认只展开"今天"：s1、s2
	step(ui.KeyDown, "claude:s1")
	step(ui.KeyDown, "grok:s2")
	step(ui.KeyDown, "grok:s2")
	step(ui.KeyUp, "claude:s1")
	step(ui.KeyUp, "claude:s1")
	// 展开"昨天"后能走进去
	h.groupOpen = map[string]bool{h.groups[2]: true}
	step(ui.KeyDown, "grok:s2")
	step(ui.KeyDown, "codex:s3")
}

func TestHistoryNestedRowTimeStaysInSidebar(t *testing.T) {
	a := previewApp(t)
	previewHistory(a, "")
	a.state.SidebarWidth = sidebarMin()
	parent := a.history.sessions[0]
	parent.UpdatedAt = time.Now()
	parent.Children = []history.Session{{
		ID: "child", Agent: "codex", Title: strings.Repeat("long_session_name_", 8),
		Cwd: "/work/very_long_directory_name", UpdatedAt: time.Now().Add(-10 * time.Minute),
		Model: "gpt-6.2-sol", Effort: "xhigh",
		LastMsg: &history.PreviewLine{Role: "assistant", Text: strings.Repeat("long_preview_token_", 8)},
	}}
	a.history.setSessions([]history.Session{parent})
	a.history.sel = ""
	tt := newTester(a.build, 900, 600)
	tt.Frame()
	// 默认收起子会话，不直接平铺显示
	if _, found := tt.Find("10 分钟前"); found {
		t.Fatal("child session should be collapsed by default")
	}
	// 点展开按钮只展开子会话，不触发选中父会话
	if err := tt.Click("展开 1 个子会话"); err != nil {
		t.Fatalf("click expand child toggle: %v (texts=%v)", err, tt.Texts())
	}
	tt.Frame()
	if a.history.sel != "" {
		t.Fatalf("expanding child sessions should not select parent row: sel=%q", a.history.sel)
	}
	root, ok := tt.Find("刚刚")
	child, childOK := tt.Find("10 分钟前")
	if !ok || !childOK || root.W == 0 || child.W == 0 {
		t.Fatalf("missing session time: %v", tt.Texts())
	}
	right := navigationWidth() + a.sidebarWidth() - navEnd
	if child.X+child.W > right || !near(child.X+child.W, root.X+root.W) {
		t.Fatalf("time outside its sidebar column: root %v, child %v, right edge %v", root, child, right)
	}
	// 再次点击收起子会话
	if err := tt.Click("收起 1 个子会话"); err != nil {
		t.Fatalf("click collapse child toggle: %v", err)
	}
	tt.Frame()
	if _, found := tt.Find("10 分钟前"); found {
		t.Fatal("child session should collapse after second click")
	}
	// 选中父卡片后再点击一次父卡片即可展开子会话，第三次点击收起
	a.c = &client.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}
	parentRect, ok := tt.Find(parent.Title)
	if !ok {
		t.Fatalf("parent card not found: %v", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: parentRect.X + parentRect.W/2, Y: parentRect.Y + 10})
	tt.Frame()
	if a.history.sel != sessionKey(parent) {
		t.Fatalf("first click on parent card should select it: sel=%q", a.history.sel)
	}
	if _, found := tt.Find("10 分钟前"); found {
		t.Fatal("first click selecting parent card should keep children collapsed")
	}
	tt.ClickAt(ui.Point{X: parentRect.X + parentRect.W/2, Y: parentRect.Y + 10})
	tt.Frame()
	if _, found := tt.Find("10 分钟前"); !found {
		t.Fatal("second click on selected parent card should expand children")
	}
	tt.ClickAt(ui.Point{X: parentRect.X + parentRect.W/2, Y: parentRect.Y + 10})
	tt.Frame()
	if _, found := tt.Find("10 分钟前"); found {
		t.Fatal("third click on selected parent card should collapse children")
	}
}

// 搜索时顶上的总计换成搜索结果的数目。
func TestHistoryTotalsFollowSearch(t *testing.T) {
	a := previewApp(t)
	previewHistory(a, "")
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	if !tt.HasText("424 个会话") {
		t.Fatalf("totals: %v", tt.Texts())
	}
	previewHistory(a, "磁盘")
	a.markDirty()
	tt.Frame()
	if !tt.HasText("3 个会话匹配") || !tt.HasText("5 条消息命中") || tt.HasText("424 个会话") {
		t.Fatalf("search totals: %v", tt.Texts())
	}
}

// 敲搜索词后结果回来之前照旧显示原来的列表，不闪"没有找到"；等久了提示正在搜索，
// 这个词的结果确实为空才显示"没有找到"。
func TestHistorySearchPending(t *testing.T) {
	a := previewApp(t)
	// 这里只推进界面的等待状态，离线客户端的真实失败会提前结束等待。
	previewHistory(a, "")
	h := &a.history
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	h.query, h.askedAt = "xyz", time.Now()
	a.markDirty()
	tt.Frame()
	if tt.HasText("没有找到“xyz”") || !tt.HasText("清理磁盘") || tt.HasText("正在搜索…") {
		t.Fatal("old list should stay while the search runs")
	}
	h.askedAt = time.Now().Add(-time.Second)
	a.markDirty()
	tt.Frame()
	if !tt.HasText("正在搜索…") {
		t.Fatal("slow search shows no progress")
	}
	h.hits, h.resQuery = nil, "xyz"
	h.setSessions(nil)
	a.markDirty()
	tt.Frame()
	if !tt.HasText("没有找到“xyz”") || tt.HasText("正在搜索…") {
		t.Fatal("empty result should say so")
	}
}

// 按文件夹分组：会话归到所在的项目（工作区目录算项目的），不在项目里的用目录名；
// 组按其中最近的会话排，切回按时间恢复原来的顺序。
func TestHistoryGroupByFolder(t *testing.T) {
	a := previewApp(t)
	previewHistory(a, "")
	h := &a.history
	a.state.HistoryByFolder = true
	a.setHistoryGrouping()
	var got []string
	for _, r := range h.groupRows() {
		if r.session < 0 {
			got = append(got, fmt.Sprintf("%s %d", r.group, r.count))
		}
	}
	want := []string{"Apps 1", "Grok 2", "Claude 1", "Halloween-3 1", "Works 1"}
	if !slices.Equal(got, want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
	if h.sessions[1].ID != "s2" || h.sessions[2].ID != "s6" {
		t.Fatalf("same folder should be adjacent: %v %v", h.sessions[1].ID, h.sessions[2].ID)
	}
	a.state.HistoryByFolder = false
	a.setHistoryGrouping()
	for i, id := range []string{"s1", "s2", "s3", "s4", "s5", "s6"} {
		if h.sessions[i].ID != id {
			t.Fatalf("time order broken at %d: %s", i, h.sessions[i].ID)
		}
	}
}

// 父会话很久没动、子会话今天更新：整棵树排在前面、归到"今天"，子会话缩进在父会话下面。
func TestHistoryGroupByTreeLatest(t *testing.T) {
	now := time.Now()
	h := &historyView{}
	h.setSessions([]history.Session{
		{Agent: "claude", ID: "other", Path: "/o", UpdatedAt: now.AddDate(0, 0, -1)},
		{Agent: "claude", ID: "parent", Path: "/p", UpdatedAt: now.AddDate(0, 0, -40),
			Children: []history.Session{{Agent: "claude", ID: "kid", Path: "/k", UpdatedAt: now}}},
	})
	if h.sessions[0].ID != "parent" || h.groups[0] != groupToday || h.groups[1] != groupYesterday {
		t.Fatalf("order = %v %v", h.sessions[0].ID, h.groups)
	}
	rows := h.groupRows()
	// 默认收起子会话：今天组只有标题 + parent，紧跟昨天组标题
	if len(rows) != 3 || rows[0].session >= 0 || rows[0].count != 1 || rows[2].session != -1 {
		t.Fatalf("collapsed rows = %+v", rows)
	}
	if s := h.rowSession(rows[1]); s.ID != "parent" || len(rows[1].path) != 0 {
		t.Fatalf("row 1 = %+v", rows[1])
	}
	// 展开父会话后，子会话紧跟其下且缩进层级为 1
	h.childOpen = map[string]bool{"/p": true}
	rows = h.groupRows()
	if len(rows) < 3 || rows[2].session < 0 {
		t.Fatalf("expanded rows = %+v", rows)
	}
	if s := h.rowSession(rows[2]); s.ID != "kid" || len(rows[2].path) != 1 {
		t.Fatalf("row 2 = %+v", rows[2])
	}
}

// 历史列表取不到时报错只写在历史页里，不弹错误条；请求还在途时定时刷新不再发第二个。
func TestFetchHistoryErrors(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	_, c := startFakeDaemon(t, map[string]rpc.Handler{"history.list": func(ctx context.Context, raw json.RawMessage) (any, error) {
		calls.Add(1)
		<-release
		return nil, rpc.Errorf(rpc.CodeConflict, "index busy")
	}})
	a := &app{c: c}
	h := &a.history
	h.visible = true
	h.mu.Lock()
	h.req = 1
	h.mu.Unlock()
	done := make(chan struct{})
	go func() {
		a.request().fetchHistory(1)
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for history.list request")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for range 3 {
		a.historyTick()
	}
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d requests in flight", n)
	}
	close(release)
	<-done
	a.runPending()
	if a.err != "" {
		t.Fatalf("err bar %q", a.err)
	}
	if h.failed == "" {
		t.Fatal("history failure was not shown in the page")
	}
}

// 索引做完（次数变了）马上刷新，不等 15 秒；同一次数不重复请求。
func TestHistoryTickFollowsIndexGen(t *testing.T) {
	var calls atomic.Int32
	_, c := startFakeDaemon(t, map[string]rpc.Handler{"history.list": func(context.Context, json.RawMessage) (any, error) {
		calls.Add(1)
		return map[string]any{}, nil
	}})
	a := &app{c: c}
	h := &a.history
	h.mu.Lock()
	h.visible = true
	h.fetched = time.Now()
	h.indexGen, h.appliedGen = 2, 1
	h.mu.Unlock()
	a.historyTick()
	deadline := time.Now().Add(3 * time.Second)
	for {
		a.runPending()
		h.mu.Lock()
		applied := h.appliedGen
		h.mu.Unlock()
		if calls.Load() > 0 && applied == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for history.list apply: calls=%d appliedGen=%d", calls.Load(), applied)
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.historyTick()
	time.Sleep(30 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d list requests", n)
	}
}

func TestStatusParamsReportsHistoryPage(t *testing.T) {
	a := &app{}
	if a.statusParams() != nil {
		t.Fatal("history page is closed")
	}
	a.history.mu.Lock()
	a.history.visible = true
	a.history.mu.Unlock()
	p, _ := a.statusParams().(map[string]any)
	if p["history"] != true {
		t.Fatalf("params %v", p)
	}
	a.history.mu.Lock()
	a.history.visible = false
	a.history.mu.Unlock()
	a.setRecentVisible(true)
	p, _ = a.statusParams().(map[string]any)
	if p["history"] != true {
		t.Fatalf("recent panel open should report history=true, got %v", p)
	}
	a.setRecentVisible(false)
	if a.statusParams() != nil {
		t.Fatalf("recent panel closed should clear history param, got %v", a.statusParams())
	}
}

// 列表不截断，搜索仍只取最相关的一批。分组条数才和顶上的总会话数一致。
func TestHistoryListUnlimited(t *testing.T) {
	var got struct {
		Limit   int    `json:"limit"`
		Query   string `json:"query"`
		StaleOK bool   `json:"staleOk"`
	}
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.list": func(ctx context.Context, raw json.RawMessage) (any, error) {
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Error(err)
			}
			return map[string]any{"sessions": []map[string]any{{"id": "a"}}}, nil
		},
		"history.search": func(ctx context.Context, raw json.RawMessage) (any, error) {
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Error(err)
			}
			return map[string]any{"hits": []map[string]any{}}, nil
		},
	})
	a := &app{c: c}
	h := &a.history
	h.mu.Lock()
	h.req = 1
	h.mu.Unlock()
	a.request().fetchHistory(1)
	a.runPending()
	if got.Query != "" || got.Limit != 0 || !got.StaleOK {
		t.Fatalf("list query=%q limit=%d staleOk=%v, want all sessions non-blocking", got.Query, got.Limit, got.StaleOK)
	}
	h.mu.Lock()
	h.wQuery = "磁盘"
	h.req = 2
	h.mu.Unlock()
	a.request().fetchHistory(2)
	a.runPending()
	if got.Query != "磁盘" || got.Limit != historySearchLimit || !got.StaleOK {
		t.Fatalf("search query=%q limit=%d staleOk=%v", got.Query, got.Limit, got.StaleOK)
	}
}

// 历史卡片：无论预览长、短（补最后两条）还是为空，卡片高度保持严格一致；模型与思考深度、悬停删除均正常。
func TestHistoryCardFixedHeightPreviewAndDelete(t *testing.T) {
	a := previewApp(t)
	now := time.Now()
	longSess := history.Session{
		Agent: "codex", ID: "long", Path: "/tmp/long.jsonl", Title: "长回复卡片", Cwd: "/work/posse",
		UpdatedAt: now.Add(-5 * time.Minute), Messages: 120, Model: "gpt-6.2-sol", Effort: "xhigh",
		LastMsg: &history.PreviewLine{Role: "assistant", Text: "已经完成全部重构与回归验证，桌面和手机两端的测试全部绿色通过，并核对了离屏预览截图。"},
	}
	shortSess := history.Session{
		Agent: "antigravity", ID: "short", Path: "/tmp/short.jsonl", Title: "短回复卡片", Cwd: "/work/posse",
		UpdatedAt: now.Add(-10 * time.Minute), Messages: 42, Model: "gemini-4-neon-medium", Effort: "medium",
		PrevMsg: &history.PreviewLine{Role: "user", Text: "合并主分支"},
		LastMsg: &history.PreviewLine{Role: "assistant", Text: "已合入"},
	}
	emptySess := history.Session{
		Agent: "claude", ID: "empty", Path: "/tmp/empty.jsonl", Title: "空预览卡片", Cwd: "/work/posse",
		UpdatedAt: now.Add(-15 * time.Minute), Messages: 3, Model: "claude-opus-5-5", Effort: "high",
	}
	tt := newTester(func() {
		ui.Column().Style(style.Width(280)).Children(func() {
			a.sessionRow(longSess, nil, 0)
			a.sessionRow(shortSess, nil, 0)
			a.sessionRow(emptySess, nil, 0)
		})
	}, 320, 420)
	tt.Frame()
	rLong, ok1 := tt.Find("长回复卡片")
	rShort, ok2 := tt.Find("短回复卡片")
	rEmpty, ok3 := tt.Find("空预览卡片")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("missing cards: %v", tt.Texts())
	}
	if !near(rLong.H, rShort.H) || !near(rLong.H, rEmpty.H) {
		t.Fatalf("card heights differ: long=%v short=%v empty=%v", rLong.H, rShort.H, rEmpty.H)
	}
	// 短回复自动带出上一条消息填满两行
	if !tt.HasText("你：合并主分支") || !tt.HasText("已合入") {
		t.Fatalf("short reply card did not show last two messages: %v", tt.Texts())
	}
	// 模型 + 思考深度展示（Codex 拼思考深度，Antigravity 模型名已含 Medium 不重复）
	if !tt.HasText("GPT-6.2 Sol XHigh") || !tt.HasText("Opus 5.5 High") || !tt.HasText("Gemini 4 Neon Medium") || tt.HasText("Gemini 4 Neon Medium Medium") {
		t.Fatalf("model/effort labels unexpected: %v", tt.Texts())
	}
	// 悬停卡片出现删除按钮
	tt.MoveTo(rLong.Center())
	tt.Frame()
	if _, ok := tt.Find("移到废纸篓"); !ok {
		t.Fatalf("hovering history card did not show trash button: %v", tt.Texts())
	}
}

// 项目历史面板：长标题/长预览不把日期撑出卡片，支持项目内搜索、按 agent 筛选、命中高亮及 Esc 清空。
func TestRecentHistorySearchAndOverflow(t *testing.T) {
	var gotQuery, gotCwd, gotSearchAgent, gotListAgent string
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.list": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Agent string `json:"agent"`
			}
			_ = json.Unmarshal(raw, &p)
			gotListAgent = p.Agent
			return map[string]any{"sessions": []history.Session{}}, nil
		},
		"history.search": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Cwd   string `json:"cwd"`
				Query string `json:"query"`
				Agent string `json:"agent"`
			}
			_ = json.Unmarshal(raw, &p)
			gotCwd, gotQuery, gotSearchAgent = p.Cwd, p.Query, p.Agent
			return map[string]any{
				"hits": []history.Hit{{
					Session: history.Session{
						Agent: "codex", ID: "hit1", Path: "/tmp/hit1.jsonl",
						Title: "命中会话标题", Cwd: p.Cwd, UpdatedAt: time.Now().Add(-3 * time.Minute),
						Messages: 18, Model: "gpt-6.2-sol", Effort: "high",
					},
					Role: "assistant", Seq: 7, Snippet: "这里命中了磁盘缓存清理关键词",
					Spans: []history.Span{{Start: 15, End: 21}},
				}},
			}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	w := &a.workspaces[0]
	now := time.Now()
	a.recent = recentView{
		key: w.ProjectID, loaded: true, poll: panelPoll{at: now},
		sessions: []history.Session{{
			Agent: "grok", ID: "long-recent", Path: "/tmp/r1.jsonl",
			Title:     strings.Repeat("VeryLongUnbrokenTitleToken", 5),
			Cwd:       w.Path,
			UpdatedAt: now.Add(-14 * time.Minute),
			Messages:  160,
			Model:     "gpt-5.4-high-fast-super-long-variant-name",
			LastMsg:   &history.PreviewLine{Role: "assistant", Text: strings.Repeat("https://example.com/very/long/path/", 6)},
		}},
	}
	const panelW = 280
	tt := newTester(func() {
		a.runPending()
		ui.Column().Style(style.Width(panelW), style.Height(480)).Children(func() { a.recentList(w) })
	}, panelW, 480)
	tt.Frame()
	// 气泡图标 + 紧凑数字样式：外层带"160 条消息"无障碍标签，内部文本是"160"
	if _, ok := tt.Find("160"); !ok {
		t.Fatalf("recent card should show compact message number like history card: %v", tt.Texts())
	}
	dateRect, ok := tt.Find("14 分钟前")
	if !ok || dateRect.W <= 0 || dateRect.X+dateRect.W > panelW {
		t.Fatalf("recent card date overflowed panel (%d): rect=%+v", panelW, dateRect)
	}
	// 输入搜索词触发项目内 history.search
	if err := tt.Click("搜索会话"); err != nil {
		t.Fatalf("click recent search: %v", err)
	}
	tt.Type("磁盘")
	tt.Frame()
	for range 40 {
		time.Sleep(20 * time.Millisecond)
		a.runPending()
		tt.Frame()
		if a.recent.resQuery == "磁盘" {
			break
		}
	}
	if gotQuery != "磁盘" || gotCwd != w.Path {
		t.Fatalf("recent search params: query=%q cwd=%q (want %q)", gotQuery, gotCwd, w.Path)
	}
	if !tt.HasText("命中会话标题") || !tt.HasText("磁盘") {
		t.Fatalf("recent search hit not rendered: %v", tt.Texts())
	}
	// 点击搜索框右侧的 agent 筛选按钮，切到 Codex：搜索和列表请求都带上 agent=codex
	if err := tt.Click("按 agent 筛选"); err != nil {
		t.Fatalf("click recent agent filter: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Codex"); err != nil {
		t.Fatalf("choose Codex in recent agent filter: %v (texts=%v)", err, tt.Texts())
	}
	tt.Frame()
	for range 40 {
		time.Sleep(20 * time.Millisecond)
		a.runPending()
		tt.Frame()
		if gotSearchAgent == "codex" && gotListAgent == "codex" {
			break
		}
	}
	if gotSearchAgent != "codex" || gotListAgent != "codex" {
		t.Fatalf("recent agent filter not sent: search=%q list=%q", gotSearchAgent, gotListAgent)
	}
	// 按 Esc 清空搜索词
	a.recent.agent = 0
	if err := tt.Click("搜索会话"); err != nil {
		t.Fatalf("refocus recent search: %v", err)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.recent.query != "" {
		t.Fatalf("Esc did not clear recent search: query=%q", a.recent.query)
	}
}

// 项目历史卡片单击在当前工作区顶部标签栏开预览标签（替换旧预览），双击常驻；
// 无论预览还是常驻，恢复/切到终端后默认关闭对应历史标签；右键可去全局历史页，删会话后关闭对应标签。
func TestWorkspaceHistoryTabPreviewPinResumeAndBoardMenu(t *testing.T) {
	now := time.Now()
	sessA := history.Session{
		Agent: "codex", ID: "sA", Path: "/tmp/sA.jsonl", Title: "会话甲",
		Cwd: "/work/posse", UpdatedAt: now.Add(-5 * time.Minute), Messages: 12, Model: "gpt-6.2-sol", Effort: "high",
	}
	sessB := history.Session{
		Agent: "claude", ID: "sB", Path: "/tmp/sB.jsonl", Title: "会话乙",
		Cwd: "/work/posse", UpdatedAt: now.Add(-10 * time.Minute), Messages: 8, Model: "claude-opus-5-5", Effort: "medium",
	}
	termID := ""
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Session string `json:"session"`
			}
			_ = json.Unmarshal(raw, &p)
			s := sessA
			body := "来自会话甲的回复"
			tid := termID
			if p.Session == "sB" {
				s = sessB
				body = "来自会话乙的回复"
				tid = ""
			}
			return map[string]any{
				"session":  s,
				"terminal": tid,
				"messages": []history.Message{{Seq: 0, Role: "assistant", Text: body, At: now}},
			}, nil
		},
		"history.resume": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{"id": termID, "workspaceId": "w1"}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	w := &a.workspaces[0]
	w.ID = "w1"
	a.selected = w.ID
	if len(w.Terminals) == 0 {
		t.Fatal("previewApp has no terminal")
	}
	termID = w.Terminals[0].ID
	a.recent = recentView{
		key: w.ProjectID, loaded: true, poll: panelPoll{at: now},
		sessions: []history.Session{sessA, sessB},
	}
	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	tt.Frame()

	// 单击会话甲：留在当前工作区，开预览标签并加载消息
	a.openHistoryTab(w, sessA, nil, "", true)
	wait := func(cond func() bool, desc string) {
		t.Helper()
		for range 50 {
			a.runPending()
			tt.Frame()
			if cond() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s (texts=%v)", desc, tt.Texts())
	}
	wait(func() bool { return tt.HasText("来自会话甲的回复") }, "sessA history tab body")
	v := a.filesFor(w)
	if a.selected != w.ID || len(v.docs) != 1 || !v.docs[0].isPreview() {
		t.Fatalf("expected 1 preview history tab in workspace: sel=%q docs=%d", a.selected, len(v.docs))
	}
	if a.activeHistoryKey(w) != sessionKey(sessA) {
		t.Fatalf("activeHistoryKey = %q, want %q", a.activeHistoryKey(w), sessionKey(sessA))
	}

	// 再单击会话乙：原地替换掉预览标签（仍只有 1 个文档标签）
	a.openHistoryTab(w, sessB, &history.Hit{Session: sessB, Role: "assistant", Seq: 0}, "回复", true)
	wait(func() bool { return tt.HasText("来自会话乙的回复") }, "sessB replaces preview tab")
	if len(v.docs) != 1 || !v.docs[0].isPreview() || v.docs[0].hist.hitSeq != 0 || v.docs[0].hist.query != "回复" {
		t.Fatalf("expected sessB preview replacement with hit: len=%d doc=%+v", len(v.docs), v.docs[0].hist)
	}

	// 双击会话乙转为常驻，再单击会话甲：应并存两个标签（乙常驻 + 甲预览）
	a.openHistoryTab(w, sessB, nil, "", false)
	if v.docs[0].isPreview() {
		t.Fatal("double-opening sessB should pin its tab")
	}
	a.openHistoryTab(w, sessA, nil, "", true)
	wait(func() bool { return tt.HasText("来自会话甲的回复") }, "sessA opened alongside pinned sessB")
	if len(v.docs) != 2 || v.docs[0].isPreview() || !v.docs[1].isPreview() {
		t.Fatalf("expected pinned sessB + preview sessA, got %d docs", len(v.docs))
	}

	// 预览标签甲点「切到正在运行的终端」后应自动关掉，常驻标签乙保留
	if err := tt.Click("切到正在运行的终端"); err != nil {
		t.Fatalf("click switch to terminal: %v", err)
	}
	tt.Frame()
	if len(v.docs) != 1 || v.docs[0].hist.currentSession().ID != "sB" {
		t.Fatalf("preview history tab should auto-close on switch to terminal, docs=%d", len(v.docs))
	}

	// 切回常驻标签乙点「继续对话」：完成后同样默认关闭该历史标签
	a.selectKey(w, docKey(v.docs[0]), true)
	a.markDirty()
	tt.Frame()
	if err := tt.Click(appL().HistoryContinueInPosse()); err != nil {
		t.Fatalf("click continue in posse on pinned tab: %v", err)
	}
	wait(func() bool { return a.activeTerm[w.ID] == termID && len(v.docs) == 0 }, "pinned tab closed after resume")

	// 想对比可再次点开卡片，并验证右键跳历史页和删会话关闭标签
	a.openHistoryTab(w, sessB, nil, "", true)
	wait(func() bool { return tt.HasText("来自会话乙的回复") }, "sessB reopened for comparison")
	a.openSessionInHistoryBoard(sessB, 0)
	if a.selected != historyBoardID || a.history.sel != sessionKey(sessB) {
		t.Fatalf("openSessionInHistoryBoard failed: selected=%q sel=%q", a.selected, a.history.sel)
	}
	a.closeHistoryDocsByKey(sessionKey(sessB))
	if len(v.docs) != 0 {
		t.Fatalf("expected trashed session tab to close, remaining=%d", len(v.docs))
	}
}

// 覆盖审查发现的关键边界：
// 1. loadHistoryDoc 在途视图换代不卡死 loading，closeTargetPreviews 清理 d.hist，切回后自动重载；
// 2. 工作区历史标签内点「打开子会话」在当前工作区打开子会话标签；
// 3. 远端只读查看身份隐藏历史写入口（继续、删除/移到废纸篓）；
// 4. 项目历史搜索报错不污染全局错误条、不误显无结果，anyWord 正常提示；
// 5. 带冒号/括号的模型名不重复拼接思考深度。
func TestHistoryReviewEdgeCases(t *testing.T) {
	now := time.Now()
	t.Run("modelMentionsEffort punctuation", func(t *testing.T) {
		m := appL()
		for _, tc := range []struct {
			model, effort, want string
		}{
			{"codex/gpt-6-astra:high", "high", "Codex/gpt 6 Astra:high"},
			{"Gemini 4 Carbon (High)", "high", "Gemini 4 carbon (high)"},
			{"gpt-6.2-sol", "xhigh", "GPT-6.2 Sol XHigh"},
		} {
			got := sessionModelLabel(m, history.Session{Model: tc.model, Effort: tc.effort})
			if got != tc.want {
				t.Errorf("sessionModelLabel(%q, %q) = %q, want %q", tc.model, tc.effort, got, tc.want)
			}
		}
	})

	t.Run("historyDoc generation change, closeTargetPreviews, and open subagent", func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		parent := history.Session{Agent: "claude", ID: "p1", Path: "/tmp/p1.jsonl", Title: "父会话", UpdatedAt: now}
		child := history.Session{Agent: "claude", ID: "c1", Path: "/tmp/c1.jsonl", Title: "子会话", UpdatedAt: now}
		_, c := startFakeDaemon(t, map[string]rpc.Handler{
			"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
				var p struct {
					Session string `json:"session"`
				}
				_ = json.Unmarshal(raw, &p)
				if calls.Add(1) == 1 {
					<-release
				}
				if p.Session == "c1" {
					return map[string]any{
						"session":  child,
						"messages": []history.Message{{Seq: 0, Role: "assistant", Text: "子会话正文", At: now}},
					}, nil
				}
				return map[string]any{
					"session": parent,
					"messages": []history.Message{
						{Seq: 0, Role: "tool", Text: "Agent", Child: "c1", ChildPath: "/tmp/c1.jsonl", At: now},
					},
				}, nil
			},
		})
		a := previewApp(t)
		a.c = c
		w := &a.workspaces[0]
		a.selected = w.ID
		a.openHistoryTab(w, parent, nil, "", true)
		d := a.filesFor(w).cur
		if d == nil || d.hist == nil || !d.hist.loading {
			t.Fatal("expected historyDoc to start loading")
		}
		// 请求在途时视图换代：旧结果丢弃且 loading 必须复位，不卡死转圈
		a.viewGeneration.Add(1)
		close(release)
		for range 50 {
			a.runPending()
			if !d.hist.loading {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if d.hist.loading || d.hist.detail != nil {
			t.Fatalf("stale load did not reset cleanly: loading=%v detail=%v", d.hist.loading, d.hist.detail)
		}
		// 重新渲染一帧自动重新拉取并渲染出「打开子会话」按钮
		tt := newTester(func() {
			a.runPending()
			a.build()
		}, 1100, 720)
		for range 50 {
			a.runPending()
			tt.Frame()
			if tt.HasText("打开子会话") {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !tt.HasText("打开子会话") {
			t.Fatalf("historyDoc did not reload after viewGeneration change: %v", tt.Texts())
		}
		// closeTargetPreviews 释放图片并允许切回后再次重载
		a.viewGeneration.Add(1)
		a.closeTargetPreviews()
		if d.hist.loading {
			t.Fatal("closeTargetPreviews left historyDoc loading")
		}
		for range 50 {
			a.runPending()
			tt.Frame()
			if d.hist.detail != nil && d.hist.detail.request.current() {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if d.hist.detail == nil || !d.hist.detail.request.current() {
			t.Fatal("historyDoc did not refresh stale request on return")
		}
		// 点击「打开子会话」应在当前工作区直接打开子会话标签
		if err := tt.Click("打开子会话"); err != nil {
			t.Fatalf("click open subagent: %v", err)
		}
		for range 50 {
			a.runPending()
			tt.Frame()
			if tt.HasText("子会话正文") {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if a.selected != w.ID || !tt.HasText("子会话正文") {
			t.Fatalf("open subagent in history tab did not open child in workspace: sel=%q texts=%v", a.selected, tt.Texts())
		}
	})

	t.Run("read-only viewer hides history write buttons", func(t *testing.T) {
		a := previewApp(t)
		a.host = &hostSession{current: hostSnapshot{Connected: true, Controlled: false, Client: a.c}}
		if a.request().canWrite() {
			t.Fatal("expected read-only viewer")
		}
		s := history.Session{
			Agent: "codex", ID: "ro1", Path: "/tmp/ro1.jsonl", Title: "只读会话", Cwd: "/work/posse",
			UpdatedAt: now.Add(-5 * time.Minute), Messages: 10,
			LastMsg: &history.PreviewLine{Role: "assistant", Text: "只读回复"},
		}
		w := &a.workspaces[0]
		a.selected = w.ID
		detail := &historyDetail{Session: s, Messages: []history.Message{{Seq: 0, Role: "assistant", Text: "正文", At: now}}}
		scroll := ui.NewScrollState()
		placed, infoOpen := true, false
		tt := newTester(func() {
			ui.Column().Style(style.Width(600), style.Height(500)).Children(func() {
				ui.Box().Key("hist-row").Children(func() { a.sessionRow(s, nil, 0) })
				ui.Box().Key("recent-row").Children(func() { a.recentSessionCard(w, s, nil) })
				a.renderSessionDetail(detail, scroll, &placed, -1, "", 1, &infoOpen, nil, nil)
			})
		}, 620, 520)
		tt.Frame()
		m := appL()
		// 悬停到卡片中心，只读视图也不应出现「继续对话」或「移到废纸篓」
		r, ok := tt.Find("只读会话")
		if !ok {
			t.Fatalf("read-only session row not found in %v", tt.Texts())
		}
		tt.MoveTo(r.Center())
		tt.Frame()
		for _, forbidden := range []string{m.HistoryContinueInPosse(), m.RecentContinue(), m.CommonMoveToTrash()} {
			if _, ok := tt.Find(forbidden); ok {
				t.Fatalf("read-only viewer exposed write action %q: %v", forbidden, tt.Texts())
			}
		}
		if !tt.HasText(m.HistoryResumeCmdShort()) {
			t.Fatalf("read-only viewer hid resume command button in dock: %v", tt.Texts())
		}
		// 展开 ··· 菜单，确认只读动作在菜单中保留且隐藏移到废纸篓
		if err := tt.Click(m.HistoryMoreActions()); err != nil {
			t.Fatalf("open read-only overflow menu: %v", err)
		}
		tt.Frame()
		if !tt.HasText(m.HistoryCopyResumeCommand()) || !tt.HasText(m.HistoryCopyHandoff()) {
			t.Fatalf("read-only viewer overflow menu hid read-only actions: %v", tt.Texts())
		}
		if tt.HasText(m.CommonMoveToTrash()) {
			t.Fatalf("read-only viewer overflow menu exposed trash action: %v", tt.Texts())
		}
	})

	t.Run("recent search error and anyWord notice", func(t *testing.T) {
		failSearch := true
		_, c := startFakeDaemon(t, map[string]rpc.Handler{
			"history.search": func(ctx context.Context, raw json.RawMessage) (any, error) {
				if failSearch {
					return nil, rpc.Errorf(rpc.CodeConflict, "index busy")
				}
				return map[string]any{
					"any": true,
					"hits": []history.Hit{{
						Session: history.Session{Agent: "codex", ID: "h1", Path: "/tmp/h1.jsonl", Title: "任意词命中", UpdatedAt: now, Messages: 4},
						Role:    "assistant", Seq: 0, Snippet: "命中片段",
					}},
				}, nil
			},
		})
		a := previewApp(t)
		a.c = c
		w := &a.workspaces[0]
		a.recent = recentView{key: w.ProjectID, loaded: true, poll: panelPoll{at: now}, query: "词甲 词乙"}
		a.searchRecent(w, 0)
		tt := newTester(func() {
			a.runPending()
			ui.Column().Style(style.Width(280), style.Height(400)).Children(func() { a.recentList(w) })
		}, 280, 400)
		for range 40 {
			a.runPending()
			tt.Frame()
			if a.recent.searchErr != "" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if a.err != "" {
			t.Fatalf("recent search error leaked to global err bar: %q", a.err)
		}
		if tt.HasText("没有找到") || a.recent.searchErr == "" {
			t.Fatalf("recent search error misreported as no results: searchErr=%q texts=%v", a.recent.searchErr, tt.Texts())
		}
		// 恢复成功后 anyWord 提示正常展示
		failSearch = false
		a.searchRecent(w, 0)
		for range 40 {
			a.runPending()
			tt.Frame()
			if a.recent.resQuery == "词甲 词乙" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !tt.HasText("其中任一词") || !tt.HasText("任意词命中") {
			t.Fatalf("recent search did not show anyWord notice and hit: %v", tt.Texts())
		}
	})
}

func TestHistoryIndexingDoesNotShiftList(t *testing.T) {
	a := previewApp(t)
	now := time.Now()
	sess := history.Session{
		Agent: "codex", ID: "s1", Path: "/tmp/s1.jsonl", Title: "稳定不抖动的会话", Cwd: "/work/posse",
		UpdatedAt: now.Add(-time.Minute), Messages: 10,
	}
	a.history.loaded = true
	a.history.status = historyStatus{Sessions: 1, Messages: 10, ByAgent: map[string]int{"codex": 1}}
	a.history.setSessions([]history.Session{sess})

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(280), style.Height(520)).Children(func() { a.historySidebar() })
		})
	}, 280, 520)
	tt.Frame()
	before, ok := tt.Find("稳定不抖动的会话")
	if !ok {
		t.Fatalf("session card missing before indexing: %v", tt.Texts())
	}

	a.history.status.Indexing = true
	a.history.status.Progress = history.Progress{Done: 120, Total: 1214}
	a.markDirty()
	tt.Frame()
	after, ok := tt.Find("稳定不抖动的会话")
	if !ok {
		t.Fatalf("session card missing during indexing: %v", tt.Texts())
	}
	if before.Y != after.Y {
		t.Fatalf("session card shifted during indexing: Y %.1f -> %.1f", before.Y, after.Y)
	}
	prog, ok := tt.Find("120/1214")
	if !ok {
		t.Fatalf("header missing compact progress: %v", tt.Texts())
	}
	title, ok := tt.Find("历史")
	if !ok || prog.Y >= before.Y || prog.Y-title.Y > 24 || title.Y-prog.Y > 24 {
		t.Fatalf("progress not aligned in header: title=%+v prog=%+v card=%+v", title, prog, before)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		for _, dark := range []bool{false, true} {
			suffix := "light"
			if dark {
				suffix = "dark"
			}
			pa := previewApp(t)
			previewHistory(pa, "")
			savePNG(t, newPreviewTester(pa, dark), "history-idle-"+suffix+".png")
			pa.history.status.Indexing = true
			pa.history.status.Progress = history.Progress{Done: 120, Total: 1214}
			savePNG(t, newPreviewTester(pa, dark), "history-indexing-"+suffix+".png")
		}
	}
}

// 项目侧边栏历史搜索：400ms 内完成不显示六边形加载中，超过 400ms 用居中六边形蜂巢加载动画替换文字提示，
// 搜索返回或按 Esc 清空后立即撤掉加载态且迟到响应不覆盖。
func TestRecentHistorySearchHexLoaderDelay(t *testing.T) {
	now := time.Now()
	releaseSlow := make(chan struct{})
	releaseCancel := make(chan struct{})
	slowEntered := make(chan struct{}, 1)
	cancelEntered := make(chan struct{}, 1)
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.search": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(raw, &p)
			switch p.Query {
			case "快查":
				return map[string]any{
					"hits": []history.Hit{{
						Session: history.Session{Agent: "codex", ID: "fast", Path: "/tmp/fast.jsonl", Title: "快查命中", UpdatedAt: now, Messages: 5},
						Role:    "assistant", Seq: 1, Snippet: "快查命中内容",
					}},
				}, nil
			case "慢查":
				select {
				case slowEntered <- struct{}{}:
				default:
				}
				<-releaseSlow
				return map[string]any{
					"hits": []history.Hit{{
						Session: history.Session{Agent: "codex", ID: "slow", Path: "/tmp/slow.jsonl", Title: "慢查命中", UpdatedAt: now, Messages: 9},
						Role:    "assistant", Seq: 2, Snippet: "慢查命中内容",
					}},
				}, nil
			case "取消测试":
				select {
				case cancelEntered <- struct{}{}:
				default:
				}
				<-releaseCancel
				return map[string]any{
					"hits": []history.Hit{{
						Session: history.Session{Agent: "codex", ID: "stale", Path: "/tmp/stale.jsonl", Title: "过期命中不应显示", UpdatedAt: now, Messages: 3},
						Role:    "assistant", Seq: 0, Snippet: "过期片段",
					}},
				}, nil
			}
			return map[string]any{"hits": []history.Hit{}}, nil
		},
	})
	t.Cleanup(func() {
		select {
		case <-releaseSlow:
		default:
			close(releaseSlow)
		}
		select {
		case <-releaseCancel:
		default:
			close(releaseCancel)
		}
	})

	a := previewApp(t)
	a.c = c
	w := &a.workspaces[0]
	a.recent = recentView{
		key: w.ProjectID, loaded: true, poll: panelPoll{at: now},
		sessions: []history.Session{{
			Agent: "claude", ID: "init1", Path: "/tmp/init1.jsonl", Title: "初始会话", Cwd: w.Path,
			UpdatedAt: now.Add(-2 * time.Minute), Messages: 6,
		}},
	}
	const panelW, panelH = 280, 480
	tt := newTester(func() {
		a.runPending()
		ui.Column().Style(style.Width(panelW), style.Height(panelH)).Children(func() { a.recentList(w) })
	}, panelW, panelH)
	tt.Frame()

	hasLoader := func() (ui.AccessInfo, bool) {
		return tt.AccessByRole(ui.RoleProgress, L().HistorySearching())
	}
	hasSearchingText := func() bool {
		for _, info := range tt.AccessAll() {
			if info.Role == ui.RoleText && strings.Contains(info.Name, L().HistorySearching()) {
				return true
			}
		}
		return false
	}

	// 1. 快搜索（< 400ms 完成）：全程不显示六边形加载中，直接渲染结果。
	a.recent.query = "快查"
	a.recent.ensureQuerySig().Set("快查")
	a.searchRecent(w, 0)
	a.markFilesDirty()
	tt.Frame()
	if _, ok := hasLoader(); ok {
		t.Fatal("fast search showed hex loader immediately")
	}
	for range 40 {
		a.runPending()
		tt.Frame()
		if a.recent.resQuery == "快查" {
			break
		}
		if _, ok := hasLoader(); ok {
			t.Fatal("fast search (<400ms) should not show hex loader")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tt.HasText("快查命中") {
		t.Fatalf("fast search hit missing: %v", tt.Texts())
	}

	// 2. 慢搜索：400ms 内保留上一轮搜索结果且不显示六边形加载中；超过 400ms 自动切到居中六边形加载中且无文字提示。
	a.recent.query = "慢查"
	a.recent.ensureQuerySig().Set("慢查")
	a.searchRecent(w, 0)
	a.markFilesDirty()
	tt.Frame()
	<-slowEntered
	if _, ok := hasLoader(); ok {
		t.Fatal("slow search showed hex loader before 400ms")
	}
	if !tt.HasText("快查命中") {
		t.Fatalf("previous hits disappeared before 400ms threshold: %v", tt.Texts())
	}
	// 250ms 时仍未满 400ms，继续保留上一轮结果（留足调度裕度避免高负载抖动）。
	a.recent.askedAt = time.Now().Add(-250 * time.Millisecond)
	a.markFilesDirty()
	tt.Frame()
	if _, ok := hasLoader(); ok {
		t.Fatal("slow search showed hex loader at 250ms (<400ms)")
	}
	if !tt.HasText("快查命中") {
		t.Fatalf("previous hits disappeared at 250ms: %v", tt.Texts())
	}
	// 等待剩余 ~150ms，验证 c.After(wait, a.markFilesDirty) 自动驱动重绘切到六边形加载中。
	var loader ui.AccessInfo
	var shown bool
	for range 40 {
		time.Sleep(15 * time.Millisecond)
		tt.Advance(15 * time.Millisecond)
		tt.Frame()
		if loader, shown = hasLoader(); shown {
			break
		}
	}
	if !shown {
		t.Fatalf("hex loader did not appear after 400ms: access=%+v", tt.AccessAll())
	}
	if hasSearchingText() {
		t.Fatalf("text searching notice still rendered alongside hex loader: access=%+v", tt.AccessAll())
	}
	if want := tileLarge(); loader.Bounds.W != want || loader.Bounds.H != want {
		t.Fatalf("hex loader size = %.1fx%.1f, want %.1fx%.1f", loader.Bounds.W, loader.Bounds.H, want, want)
	}
	cx := loader.Bounds.X + loader.Bounds.W/2
	if cx < panelW/2-8 || cx > panelW/2+8 {
		t.Fatalf("hex loader not horizontally centered: bounds=%+v panelW=%d", loader.Bounds, panelW)
	}
	if loader.Bounds.Y < 140 || loader.Bounds.Y > 340 {
		t.Fatalf("hex loader not vertically centered in list area: bounds=%+v panelH=%d", loader.Bounds, panelH)
	}

	// 放行慢搜索，六边形加载中消失并展示命中结果。
	close(releaseSlow)
	for range 40 {
		a.runPending()
		tt.Frame()
		if a.recent.resQuery == "慢查" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := hasLoader(); ok {
		t.Fatal("hex loader stayed visible after slow search finished")
	}
	if !tt.HasText("慢查命中") {
		t.Fatalf("slow search hit missing after completion: %v", tt.Texts())
	}

	// 3. 显示六边形加载中时按 Esc 清空搜索词：立刻恢复初始列表，迟到响应不覆盖。
	a.recent.query = "取消测试"
	a.recent.ensureQuerySig().Set("取消测试")
	a.searchRecent(w, 0)
	a.recent.askedAt = time.Now().Add(-recentSearchLoadingDelay - 10*time.Millisecond)
	a.markFilesDirty()
	tt.Frame()
	<-cancelEntered
	if _, ok := hasLoader(); !ok {
		t.Fatal("hex loader did not appear for slow cancel test")
	}
	if err := tt.Click("搜索会话"); err != nil {
		t.Fatalf("focus recent search before Esc: %v", err)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := hasLoader(); ok {
		t.Fatal("hex loader stayed visible after Esc cleared search")
	}
	if !tt.HasText("初始会话") {
		t.Fatalf("initial sessions not restored after Esc: %v", tt.Texts())
	}
	close(releaseCancel)
	time.Sleep(40 * time.Millisecond)
	a.runPending()
	tt.Frame()
	if tt.HasText("过期命中不应显示") || !tt.HasText("初始会话") {
		t.Fatalf("stale canceled search overwrote session list: %v", tt.Texts())
	}

	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		for _, dark := range []bool{false, true} {
			suffix := "light"
			if dark {
				suffix = "dark"
			}
			pa := previewApp(t)
			pw := &pa.workspaces[0]
			pa.recent = recentView{
				key:       pw.ProjectID,
				loaded:    true,
				poll:      panelPoll{at: now},
				query:     "搜索关键词",
				searching: true,
				askedAt:   now.Add(-time.Second),
			}
			pt := newTester(func() {
				c := ui.Current()
				c.SetTheme(posseTheme(dark))
				_, pal := curPalette()
				ui.Column().Style(style.Width(panelW), style.Height(panelH), style.Background(pal.side)).Children(func() {
					pa.recentList(pw)
				})
			}, panelW, panelH)
			pt.Frame()
			savePNG(t, pt, "recent-search-loader-"+suffix+".png")
		}
	}
}
