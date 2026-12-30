package app

import (
	"context"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func TestPinnedParkedTabsAndSidebar(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "t-run", WorkspaceID: w.ID, Agent: "claude", Name: "运行中会话", Running: true, Pinned: true},
		{ID: "t-parked", WorkspaceID: w.ID, Agent: "codex", Name: "休眠固定会话", SessionID: "sid-parked", Pinned: true, Parked: true},
		{ID: "t-shell", WorkspaceID: w.ID, Name: "普通终端", Running: true},
	}
	a.selected = w.ID
	a.activeTerm[w.ID] = "t-run"

	// 1. 休眠项不出现在标签栏、切标签序列和「只看运行中」列表
	keys := a.tabKeys(w)
	if slices.Contains(keys, "t-parked") {
		t.Fatalf("parked session must not appear in tabKeys: %v", keys)
	}
	for _, stop := range a.tabOrder(w) {
		if stop.term == "t-parked" {
			t.Fatalf("parked session must not appear in tabOrder")
		}
	}
	if running := agentSessions(w.Terminals); slices.ContainsFunc(running, func(x terminalInfo) bool { return x.ID == "t-parked" }) {
		t.Fatalf("parked session must not appear in running list")
	}

	// 2. 休眠项按原位出现在侧栏会话列表，且名字不退回「已退出」
	side := sidebarSessions(w.Terminals)
	if len(side) != 3 || side[1].ID != "t-parked" {
		t.Fatalf("sidebarSessions should keep parked in place: %+v", side)
	}
	m := L()
	if _, detail := a.terminalDisplay(m, w.Terminals[1]); detail != "休眠固定会话" {
		t.Fatalf("parked terminalDisplay = %q, want 休眠固定会话", detail)
	}
	if got := sessionID(w.Terminals[1]); got != "sid-parked" {
		t.Fatalf("parked sessionID = %q, want sid-parked", got)
	}

	// 3. 只有休眠项的工作区不会自动选中并拉起休眠项
	wOnly := &workspace{ID: "w-parked-only", Terminals: []terminalInfo{w.Terminals[1]}}
	if cur := a.currentTerminal(wOnly); cur != nil {
		t.Fatalf("currentTerminal on parked-only workspace = %+v, want nil", cur)
	}

	// 4. 在侧栏点击休眠项先进入只读历史预览，不拉起进程
	a.previewParked(w.ID, w.Terminals[1])
	if pt := a.previewingParked(w); pt == nil || pt.ID != "t-parked" {
		t.Fatalf("previewingParked = %+v, want t-parked", pt)
	}
	if a.isOpenTab(w.Terminals[1]) {
		t.Fatal("parked item must not become open tab while previewing")
	}
	if got := a.selectedSession(w); got != "t-parked" {
		t.Fatalf("selectedSession while previewing parked = %q, want t-parked", got)
	}

	// 5. 普通 askClose 对已休眠项保持无操作，不触发取消固定或确认框
	a.askClose(m, w.Terminals[1])
	if a.confirming {
		t.Fatal("askClose on parked terminal must not open confirm dialog")
	}

	// 6. 预览休眠项时，键盘切标签（stepTab）必须退出预览并切到下一个标签
	a.stepTab(w, 1)
	if a.previewingParked(w) != nil {
		t.Fatal("stepTab must exit parked preview")
	}
	if a.activeTerm[w.ID] != "t-shell" {
		t.Fatalf("activeTerm after stepTab = %q, want t-shell", a.activeTerm[w.ID])
	}
}

func TestParkedPreviewLayoutSyncCancelAndViewerQuiet(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "t-run", WorkspaceID: w.ID, Agent: "claude", Name: "运行中", Running: true},
		{ID: "t-parked", WorkspaceID: w.ID, Agent: "codex", Name: "休眠会话", SessionID: "sid-v1", Pinned: true, Parked: true},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t-run"

	// 1. 布局自动同步（syncColumns）不应意外退出休眠预览
	canceled := false
	ctx, cancel := context.WithCancel(context.Background())
	a.parkedPreview = parkedPreviewView{
		wsID:   w.ID,
		termID: "t-parked",
		cancel: func() { canceled = true; cancel() },
		detail: &historyDetail{Session: history.Session{Agent: "codex", ID: "sid-v1", Title: "休眠会话"}},
	}
	a.syncColumns(w)
	if a.previewingParked(w) == nil || canceled {
		t.Fatalf("syncColumns unexpectedly cleared parked preview: canceled=%v", canceled)
	}

	// 2. 离开工作区时必须清理预览并取消在途请求
	a.selected = historyBoardID
	tt := newTester(a.build, 1000, 700)
	tt.Frame()
	if a.parkedPreview.termID != "" || !canceled || ctx.Err() == nil {
		t.Fatalf("leaving workspace must clear parkedPreview and cancel request: termID=%q canceled=%v", a.parkedPreview.termID, canceled)
	}

	// 3. 预览休眠会话时，顶部保留已有标签并在标签栏中展示休眠预览标签与关闭按钮，下方以历史详情布局展示模型名
	a.selected = w.ID
	a.parkedPreview = parkedPreviewView{
		wsID:   w.ID,
		termID: "t-parked",
		detail: &historyDetail{Session: history.Session{
			Agent: "codex", ID: "sid-v1", Title: "休眠会话", Model: "gpt-5.4",
		}},
	}
	m := locales.In("zh-Hans")
	ttBand := newTester(a.build, 1000, 700)
	ttBand.Frame()
	if !ttBand.HasText("运行中") || !ttBand.HasText("休眠会话") || !ttBand.HasText(shortModel("gpt-5.4")) {
		t.Fatalf("parked preview must render running tab, parked preview tab, and model in history-detail layout")
	}
	if err := ttBand.Click(a.withKey(m.CommonClose(), "closeTab")); err != nil {
		t.Fatalf("expected close button in parked preview tab: %v", err)
	}
	ttBand.Frame()
	if a.previewingParked(w) != nil {
		t.Fatalf("clicking close button on parked preview tab must clear parked preview")
	}

	// 4. SSH 查看态渲染休眠预览与菜单必须安静（绝不写 a.err）且隐藏写操作
	viewerApp, _ := requestTestApp(t, "remote-1")
	a.host = viewerApp.host
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"terminal.pin.v1"}}
	a.selected = w.ID
	a.err = ""
	a.parkedPreview = parkedPreviewView{
		wsID:   w.ID,
		termID: "t-parked",
		detail: &historyDetail{Session: history.Session{Agent: "codex", ID: "sid-v1", Title: "休眠会话"}},
	}
	tt2 := newTester(func() {
		a.parkedSessionPreview(w, w.Terminals[1])
		pm := newPopMenu(new(int), -1)
		a.sessionMenu(m, pm, w.Terminals[1], nil)
		for _, it := range pm.items {
			if it.label == m.TabRename() || it.label == m.TabResetName() || it.label == m.TabPin() || it.label == m.TabUnpin() {
				t.Errorf("viewer parked sessionMenu must hide write item %q", it.label)
			}
		}
	}, 900, 600)
	tt2.Frame()
	if a.err != "" {
		t.Fatalf("viewer render set unexpected error: %q", a.err)
	}
	if tt2.HasText(m.HistoryWakeAndContinue()) || tt2.HasText(m.HistoryContinueInPosse()) || tt2.HasText(m.TabUnpin()) {
		t.Fatal("viewer parked preview must hide Continue/Wake and Unpin buttons")
	}
	if err := tt2.Click(m.HistoryMoreActions()); err != nil {
		t.Fatalf("open viewer parked preview overflow menu: %v", err)
	}
	tt2.Frame()
	if tt2.HasText(m.TabUnpin()) {
		t.Fatal("viewer parked preview overflow menu must hide Unpin item")
	}
}

func TestParkedPreviewSplitFocusEmptyPaneCrossWorkspaceAndZoom(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "t-left", WorkspaceID: w.ID, Agent: "claude", Name: "左侧终端", Running: true},
		{ID: "t-right", WorkspaceID: w.ID, Agent: "codex", Name: "右侧终端", Running: true},
		{ID: "t-parked", WorkspaceID: w.ID, Agent: "codex", Name: "休眠预览项", SessionID: "sid-split", Pinned: true, Parked: true},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t-left"
	a.state.Panes = map[string]layoutState{
		w.ID: {
			Focus: "p1",
			Root: paneNode{
				Split: splitH,
				Kids: []paneNode{
					{ID: "p1", Tabs: []string{"t-left"}, Active: "t-left", Share: 1},
					{ID: "p2", Tabs: []string{"t-right"}, Active: "t-right", Share: 1},
				},
			},
		},
	}
	m := locales.In("zh-Hans")
	tt := newTester(a.build, 1200, 700)
	tt.Frame()

	// 1. 左格打开休眠预览 -> 点右格标签 -> 再点回左格预览标签 -> ⌘W 必须关闭左格预览而非右格终端
	a.previewParked(w.ID, w.Terminals[2])
	a.parkedPreview.detail = &historyDetail{Session: history.Session{Agent: "codex", ID: "sid-split", Title: "休眠预览项"}}
	tt.Frame()
	if a.parkedPreview.paneID != "p1" || !a.parkedPreviewFocused(w) {
		t.Fatalf("expected preview anchored & focused on p1, got paneID=%q pane=%d", a.parkedPreview.paneID, a.pane)
	}
	// 切去右格（模拟点右格运行中标签或键盘切格）
	a.focusColumn(w, 1, true)
	tt.Frame()
	if a.pane != 1 || a.previewingParked(w) == nil || a.parkedPreviewFocused(w) {
		t.Fatalf("focusing right pane must keep left parked preview intact: pane=%d preview=%v focused=%v", a.pane, a.previewingParked(w) != nil, a.parkedPreviewFocused(w))
	}
	// 点击左格预览标签切回左格，再渲染一帧验证 syncColumns 不会把焦点拉回右格
	if err := tt.Click("休眠预览项"); err != nil {
		t.Fatalf("click parked preview tab: %v", err)
	}
	tt.Frame()
	if a.pane != 0 || !a.parkedPreviewFocused(w) {
		t.Fatalf("clicking back to parked preview tab must keep focus on p1 after next frame: pane=%d", a.pane)
	}
	a.closeTab(m)
	if a.previewingParked(w) != nil || a.confirming {
		t.Fatalf("Cmd+W on focused parked preview must close preview without touching right terminal: preview=%v confirming=%v", a.previewingParked(w) != nil, a.confirming)
	}

	// 2. 预览覆盖左格最后一个普通标签时，移除该底层标签不应把预览挪到右格；关闭预览后再收起空格
	a.focusColumn(w, 0, true)
	tt.Frame()
	a.previewParked(w.ID, w.Terminals[2])
	a.parkedPreview.detail = &historyDetail{Session: history.Session{Agent: "codex", ID: "sid-split", Title: "休眠预览项"}}
	tt.Frame()
	w.Terminals = []terminalInfo{
		{ID: "t-right", WorkspaceID: w.ID, Agent: "codex", Name: "右侧终端", Running: true},
		{ID: "t-parked", WorkspaceID: w.ID, Agent: "codex", Name: "休眠预览项", SessionID: "sid-split", Pinned: true, Parked: true},
	}
	a.dropColumnKey(w, "t-left")
	tt.Frame()
	if len(a.cols) != 2 || a.parkedPreviewCol(w) != 0 || a.cols[1].active != "t-right" {
		t.Fatalf("closing last underlying tab must keep preview in p1 and leave right pane untouched: cols=%+v pcol=%d", a.cols, a.parkedPreviewCol(w))
	}
	a.clearParkedPreview()
	tt.Frame()
	if len(a.cols) != 1 || a.cols[0].active != "t-right" {
		t.Fatalf("clearing preview must collapse empty pane back to single pane: cols=%+v", a.cols)
	}

	// 3. 跨工作区打开休眠预览应锚定目标工作区的焦点格（p2），而非来源工作区的焦点格（p1）
	w2 := &a.workspaces[1]
	w2.Terminals = []terminalInfo{
		{ID: "w2-left", WorkspaceID: w2.ID, Agent: "claude", Name: "目标左", Running: true},
		{ID: "w2-right", WorkspaceID: w2.ID, Agent: "codex", Name: "目标右", Running: true},
		{ID: "w2-parked", WorkspaceID: w2.ID, Agent: "codex", Name: "目标休眠", SessionID: "sid-w2", Pinned: true, Parked: true},
	}
	a.indexWorkspaces()
	a.state.Panes[w2.ID] = layoutState{
		Focus: "p2",
		Root: paneNode{
			Split: splitH,
			Kids: []paneNode{
				{ID: "p1", Tabs: []string{"w2-left"}, Active: "w2-left", Share: 1},
				{ID: "p2", Tabs: []string{"w2-right"}, Active: "w2-right", Share: 1},
			},
		},
	}
	a.activeTerm[w2.ID] = "w2-right"
	a.selected = w.ID
	tt.Frame()
	a.previewParked(w2.ID, w2.Terminals[2])
	tt.Frame()
	if a.parkedPreview.paneID != "p2" || a.parkedPreviewCol(w2) != 1 {
		t.Fatalf("cross-workspace preview must bind to target focus pane p2, got paneID=%q col=%d", a.parkedPreview.paneID, a.parkedPreviewCol(w2))
	}
	a.clearParkedPreview()

	// 4. 预览覆盖图片标签时，字号缩放只调编辑器/Markdown 字号，不缩放隐藏的图片
	a.selected = w.ID
	v := a.filesFor(w)
	imgDoc := &fileDoc{fileDocument: &fileDocument{path: "a.png", kind: docImage}, iv: imageView{zoom: 2}}
	v.docs = []*fileDoc{imgDoc}
	v.cur = imgDoc
	a.activeTerm[w.ID] = filesTabID
	a.editorSize = 16
	a.parkedPreview = parkedPreviewView{
		wsID:   w.ID,
		termID: "t-parked",
		detail: &historyDetail{Session: history.Session{Agent: "codex", ID: "sid-split", Title: "休眠预览项"}},
	}
	tt.Frame()
	a.zoomActiveView(w, 0)
	if imgDoc.iv.zoom != 2 {
		t.Fatalf("zoom while parked preview covers image must not touch hidden image zoom, got %v", imgDoc.iv.zoom)
	}
	if a.editorSize != defaultEditorFontSize {
		t.Fatalf("zoom reset while parked preview focused must reset editorSize, got %v", a.editorSize)
	}

	// 5. 只有一个普通标签且无其他工作区有标签时，stepTab 也能退出聚焦的休眠预览
	w2.Terminals = nil
	v.docs = nil
	v.cur = nil
	a.activeTerm[w.ID] = "t-right"
	a.stepTab(w, 1)
	if a.previewingParked(w) != nil || a.activeTerm[w.ID] != "t-right" {
		t.Fatalf("stepTab with single normal tab must exit focused parked preview: preview=%v active=%q", a.previewingParked(w) != nil, a.activeTerm[w.ID])
	}

	// 6. 隐藏侧栏时，在休眠预览标签上发起重命名仍渲染输入框并响应键盘取消
	a.state.SidebarHidden = true
	a.parkedPreview = parkedPreviewView{
		wsID:   w.ID,
		termID: "t-parked",
		detail: &historyDetail{Session: history.Session{Agent: "codex", ID: "sid-split", Title: "休眠预览项"}},
	}
	a.startRename(m, w.Terminals[1])
	tt.Frame()
	if a.renaming != "t-parked" {
		t.Fatalf("renaming state cleared unexpectedly: %q", a.renaming)
	}
	if _, hasInput := tt.Find(m.TabRenameLabel()); !hasInput {
		t.Fatalf("expected inline rename input %q to be exposed in accessibility tree when sidebar is hidden", m.TabRenameLabel())
	}
	if _, hasClose := tt.Find(a.withKey(m.CommonClose(), "closeTab")); hasClose {
		t.Fatalf("expected inline rename input to replace static parked preview tab body when sidebar is hidden")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.renaming != "" {
		t.Fatalf("expected rename input in parked preview tab to handle Escape and exit renaming, got %q", a.renaming)
	}
}

func TestOpenParkedDoesNotStealFocusAfterSwitchingFileAcrossPanes(t *testing.T) {
	a := previewApp(t)
	reqApp, f := requestTestApp(t, "remote-open-parked")
	takeRequestTestControl(t, reqApp)
	a.host = reqApp.host
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "t-parked", WorkspaceID: w.ID, Agent: "codex", Name: "休眠项", SessionID: "sid-r", Pinned: true, Parked: true},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	v := a.filesFor(w)
	doc1 := &fileDoc{fileDocument: &fileDocument{path: "a.go", kind: docText, started: true}}
	doc2 := &fileDoc{fileDocument: &fileDocument{path: "b.go", kind: docText, started: true}}
	v.docs = []*fileDoc{doc1, doc2}
	v.cur = doc1
	a.activeTerm[w.ID] = filesTabID
	a.state.Panes = map[string]layoutState{
		w.ID: {
			Focus: "p1",
			Root: paneNode{
				Split: splitH,
				Kids: []paneNode{
					{ID: "p1", Tabs: []string{docKey(doc1)}, Active: docKey(doc1), Share: 1},
					{ID: "p2", Tabs: []string{docKey(doc2)}, Active: docKey(doc2), Share: 1},
				},
			},
		},
	}

	// 拦截 terminal.resume，让恢复请求在我们切到右格文件后再返回
	gate := make(chan struct{})
	called := make(chan struct{})
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, call rpc.DesktopCall) (any, error) {
		if call.Method == "terminal.resume" {
			close(called)
			<-gate
			return terminalInfo{ID: "t-parked", WorkspaceID: w.ID, Agent: "codex", Name: "休眠项", Running: true, Pinned: true}, nil
		}
		return nil, context.Canceled
	}
	f.mu.Unlock()

	tt := newTester(a.build, 1200, 700)
	tt.Frame()
	a.previewParked(w.ID, w.Terminals[0])
	tt.Frame()
	a.openParked(w.ID, w.Terminals[0])
	<-called

	// 等待恢复期间切去右格的另一个文件标签（两边 activeTerm 都是 filesTabID）
	a.focusColumn(w, 1, true)
	tt.Frame()
	close(gate)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if _, busy := a.resumingParked["t-parked"]; !busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, busy := a.resumingParked["t-parked"]; busy {
		t.Fatal("openParked did not finish in time")
	}
	if a.activeTerm[w.ID] != filesTabID || v.cur != doc2 || a.pane != 1 {
		t.Fatalf("resuming parked session must not steal focus from right pane file: active=%q cur=%v pane=%d", a.activeTerm[w.ID], v.cur, a.pane)
	}
}

func TestOpenParkedFromPreviewActivatesResumedTerminal(t *testing.T) {
	setup := func(t *testing.T, id string, terms []terminalInfo) (*app, *workspace, *hostControlFixture, *atomic.Bool) {
		t.Helper()
		a := previewApp(t)
		reqApp, f := requestTestApp(t, id)
		takeRequestTestControl(t, reqApp)
		a.host = reqApp.host
		w := &a.workspaces[0]
		w.Terminals = slices.Clone(terms)
		a.indexWorkspaces()
		a.selected = w.ID
		var resumed atomic.Bool
		wsSnap := *w
		projSnap := slices.Clone(a.projects)
		f.mu.Lock()
		f.desktopCall = func(_ context.Context, call rpc.DesktopCall) (any, error) {
			switch call.Method {
			case "terminal.resume":
				resumed.Store(true)
				for _, tm := range terms {
					if tm.ID == "t-parked" {
						tm.Parked = false
						tm.Running = true
						return tm, nil
					}
				}
				return terminalInfo{ID: "t-parked", WorkspaceID: wsSnap.ID, Agent: "codex", Running: true, Pinned: true}, nil
			case "project.list":
				return projSnap, nil
			case "daemon.status":
				return daemonStatus{Version: "test"}, nil
			case "workspace.list":
				cur := wsSnap
				cur.Terminals = slices.Clone(terms)
				if resumed.Load() {
					for i := range cur.Terminals {
						if cur.Terminals[i].ID == "t-parked" {
							cur.Terminals[i].Parked = false
							cur.Terminals[i].Running = true
						}
					}
				}
				return []workspace{cur}, nil
			case "task.list":
				return []taskInfo{}, nil
			case "schedule.list":
				return []scheduleInfo{}, nil
			default:
				return nil, context.Canceled
			}
		}
		f.mu.Unlock()
		return a, w, f, &resumed
	}

	waitDone := func(t *testing.T, a *app, tt *ui.Tester) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			if tt != nil {
				tt.Frame()
			}
			if _, busy := a.resumingParked["t-parked"]; !busy {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("openParked did not finish in time")
	}

	t.Run("single_pane_switches_to_resumed_instead_of_previous", func(t *testing.T) {
		a, w, _, _ := setup(t, "remote-open-parked-single", []terminalInfo{
			{ID: "t-prev", WorkspaceID: "w1", Agent: "claude", Name: "前面的会话", Running: true},
			{ID: "t-parked", WorkspaceID: "w1", Agent: "codex", Name: "目标固定会话", SessionID: "sid-target", Pinned: true, Parked: true},
		})
		a.activeTerm[w.ID] = "t-prev"
		tt := newTester(a.build, 1000, 700)
		tt.Frame()

		a.previewParked(w.ID, w.Terminals[1])
		tt.Frame()
		a.openParked(w.ID, w.Terminals[1])
		waitDone(t, a, tt)

		w = a.workspace(w.ID)
		if a.parkedPreview.termID != "" {
			t.Fatalf("parkedPreview should be cleared after resume, got %q", a.parkedPreview.termID)
		}
		if a.activeTerm[w.ID] != "t-parked" {
			t.Fatalf("activeTerm = %q, want t-parked (must not fall back to t-prev)", a.activeTerm[w.ID])
		}
		if cur := a.currentTerminal(w); cur == nil || cur.ID != "t-parked" {
			t.Fatalf("currentTerminal = %+v, want t-parked", cur)
		}
	})

	t.Run("empty_split_preview_pane_keeps_split_and_focuses_resumed", func(t *testing.T) {
		a, w, _, _ := setup(t, "remote-open-parked-empty-split", []terminalInfo{
			{ID: "t-right", WorkspaceID: "w1", Agent: "claude", Name: "右侧会话", Running: true},
			{ID: "t-parked", WorkspaceID: "w1", Agent: "codex", Name: "左侧固定会话", SessionID: "sid-left", Pinned: true, Parked: true},
		})
		a.activeTerm[w.ID] = "t-gone"
		a.state.Panes = map[string]layoutState{
			w.ID: {
				Focus: "p1",
				Root: paneNode{
					Split: splitH,
					Kids: []paneNode{
						{ID: "p1", Tabs: nil, Active: "", Share: 1},
						{ID: "p2", Tabs: []string{"t-right"}, Active: "t-right", Share: 1},
					},
				},
			},
		}
		a.parkedPreview = parkedPreviewView{wsID: w.ID, termID: "t-parked", paneID: "p1"}
		tt := newTester(a.build, 1200, 700)
		tt.Frame()

		a.openParked(w.ID, w.Terminals[1])
		waitDone(t, a, tt)
		tt.Frame()

		if len(a.cols) != 2 || a.pane != 0 || a.cols[0].active != "t-parked" || a.cols[1].active != "t-right" {
			t.Fatalf("expected resumed session in left split pane p1, got cols=%+v pane=%d", a.cols, a.pane)
		}
		if a.activeTerm[w.ID] != "t-parked" {
			t.Fatalf("activeTerm = %q, want t-parked", a.activeTerm[w.ID])
		}
	})

	t.Run("closing_preview_during_resume_does_not_steal_focus", func(t *testing.T) {
		a, w, f, _ := setup(t, "remote-open-parked-closed-preview", []terminalInfo{
			{ID: "t-prev", WorkspaceID: "w1", Agent: "claude", Name: "前面的会话", Running: true},
			{ID: "t-parked", WorkspaceID: "w1", Agent: "codex", Name: "目标固定会话", SessionID: "sid-target", Pinned: true, Parked: true},
		})
		a.activeTerm[w.ID] = "t-prev"
		gate := make(chan struct{})
		called := make(chan struct{})
		f.mu.Lock()
		orig := f.desktopCall
		f.desktopCall = func(ctx context.Context, call rpc.DesktopCall) (any, error) {
			if call.Method == "terminal.resume" {
				close(called)
				<-gate
			}
			return orig(ctx, call)
		}
		f.mu.Unlock()

		tt := newTester(a.build, 1000, 700)
		tt.Frame()
		a.previewParked(w.ID, w.Terminals[1])
		tt.Frame()
		a.openParked(w.ID, w.Terminals[1])
		<-called

		// 等待恢复期间用户主动关掉预览退回前面的会话，恢复完成后不应抢走焦点。
		a.clearParkedPreview()
		tt.Frame()
		close(gate)
		waitDone(t, a, tt)

		if a.activeTerm[w.ID] != "t-prev" {
			t.Fatalf("activeTerm = %q, want t-prev after user closed preview", a.activeTerm[w.ID])
		}
	})
}

func TestAskCloseConfirmChoices(t *testing.T) {
	a := previewApp(t)
	a.state.CloseNoConfirm = false
	m := locales.In("zh-Hans")

	// 1. 未固定的运行中 Agent 会话：弹出三按钮确认框，默认聚焦取消，提供「固定并关闭」
	unpinned := terminalInfo{ID: "t1", Agent: "claude", Running: true}
	a.askClose(m, unpinned)
	if !a.confirming || a.confirmAltDo == nil || a.confirmAltVerb != m.AppPinAndClose() || !a.confirmFocusCancel {
		t.Fatalf("unpinned close confirm = confirming:%v alt:%q focusCancel:%v", a.confirming, a.confirmAltVerb, a.confirmFocusCancel)
	}
	// 渲染确认框验证取消与固定并关闭按钮都可见
	tt := newTester(a.confirmDialog, 600, 400)
	tt.Frame()
	if !tt.HasText(m.CommonCancel()) || !tt.HasText(m.AppPinAndClose()) || !tt.HasText(m.CommonClose()) {
		t.Fatalf("expected 3 buttons in unpinned close confirm dialog")
	}

	// 2. 连到不支持 terminal.pin.v1 的旧 daemon：退回普通两按钮确认框，不提供「固定并关闭」
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"models.v1"}}
	a.askClose(m, unpinned)
	if !a.confirming || a.confirmAltDo != nil || a.confirmBody != m.AppCloseBody() {
		t.Fatalf("legacy daemon close confirm = alt:%v body:%q", a.confirmAltDo != nil, a.confirmBody)
	}
	a.remoteInfo = nil

	// 3. 已固定的运行中 Agent 会话：两按钮确认框，正文说明会保留在侧栏；有明确会话标题时展示副标题
	pinned := terminalInfo{ID: "t2", Agent: "claude", Running: true, Pinned: true, SessionTitle: "1227｜文档｜登录页协议自动续行"}
	a.askClose(m, pinned)
	if !a.confirming || a.confirmAltDo != nil || a.confirmBody != m.AppClosePinnedBody() || a.confirmSubtitle != "1227｜文档｜登录页协议自动续行" {
		t.Fatalf("pinned close confirm = alt:%v body:%q subtitle:%q", a.confirmAltDo != nil, a.confirmBody, a.confirmSubtitle)
	}
	ttPinned := newTester(a.confirmDialog, 600, 400)
	ttPinned.Frame()
	if !ttPinned.HasText("1227｜文档｜登录页协议自动续行") {
		t.Fatalf("expected session title in close confirm dialog, got texts=%v", ttPinned.Texts())
	}

	// 4. 已固定但 agent 已退回 shell 的会话：关闭确认仍按固定会话提示且保留原 agent 名称；默认同名标题与 Claude Code 不重复展示副标题
	exitedPinned := terminalInfo{ID: "t2b", ExitedAgent: "antigravity", Title: "Antigravity", Running: true, Pinned: true}
	a.askClose(m, exitedPinned)
	if !a.confirming || a.confirmAltDo != nil || a.confirmBody != m.AppClosePinnedBody() || a.confirmTitle != m.AppCloseConfirm("Antigravity") || a.confirmSubtitle != "" {
		t.Fatalf("exited pinned close confirm = title:%q subtitle:%q alt:%v body:%q", a.confirmTitle, a.confirmSubtitle, a.confirmAltDo != nil, a.confirmBody)
	}
	defaultClaude := terminalInfo{ID: "t2d", Agent: "claude", Title: "✳ Claude Code", Running: true, Pinned: true}
	a.askClose(m, defaultClaude)
	if a.confirmSubtitle != "" {
		t.Fatalf("default Claude Code title should not emit confirmSubtitle, got %q", a.confirmSubtitle)
	}

	// 5. 未固定且 agent 已退回 shell 的会话：回到普通终端确认文案
	exitedUnpinned := terminalInfo{ID: "t2c", ExitedAgent: "antigravity", Running: true}
	a.askClose(m, exitedUnpinned)
	if !a.confirming || a.confirmAltDo != nil || a.confirmBody != m.AppCloseBody() || a.confirmTitle != m.AppCloseConfirm(m.TermName()) || a.confirmSubtitle != "" {
		t.Fatalf("exited unpinned close confirm = title:%q subtitle:%q alt:%v body:%q", a.confirmTitle, a.confirmSubtitle, a.confirmAltDo != nil, a.confirmBody)
	}

	// 6. 普通 Shell：保持原两按钮与原文案；无自定义名时无副标题，重命名后展示自定义标题
	shell := terminalInfo{ID: "t3", Running: true}
	a.askClose(m, shell)
	if !a.confirming || a.confirmAltDo != nil || a.confirmBody != m.AppCloseBody() || a.confirmSubtitle != "" {
		t.Fatalf("shell close confirm = alt:%v body:%q subtitle:%q", a.confirmAltDo != nil, a.confirmBody, a.confirmSubtitle)
	}
	namedShell := terminalInfo{ID: "t3b", Name: "后端日志", Running: true}
	a.askClose(m, namedShell)
	if a.confirmSubtitle != "后端日志" {
		t.Fatalf("named shell close confirm subtitle = %q, want %q", a.confirmSubtitle, "后端日志")
	}
	// 普通 confirm 调用必须清掉前一次遗留的 confirmSubtitle
	a.confirm("普通确认", "正文", "确定", nil)
	if a.confirmSubtitle != "" {
		t.Fatalf("confirm() did not clear previous confirmSubtitle: %q", a.confirmSubtitle)
	}
}

func TestExitedAgentTabAndSidebarKeepIconAndPin(t *testing.T) {
	a := previewApp(t)
	m := locales.In("zh-Hans")
	w := &a.workspaces[0]
	exitedPinned := terminalInfo{ID: "t-exited-pin", WorkspaceID: w.ID, ExitedAgent: "antigravity", SessionTitle: "1130｜文档｜周报", Running: true, Pinned: true}
	exitedUnpinned := terminalInfo{ID: "t-exited", WorkspaceID: w.ID, ExitedAgent: "antigravity", SessionTitle: "临时排查", Running: true}
	legacyPinned := terminalInfo{ID: "t-legacy-pin", WorkspaceID: w.ID, SessionTitle: "旧版固定", Running: true, Pinned: true}
	shell := terminalInfo{ID: "t-shell", WorkspaceID: w.ID, Title: "zsh", Running: true}

	if !hasSessionTile(exitedPinned) || displayAgent(exitedPinned) != "antigravity" {
		t.Fatalf("exitedPinned tile=%v agent=%q", hasSessionTile(exitedPinned), displayAgent(exitedPinned))
	}
	if hasSessionTile(exitedUnpinned) || displayAgent(exitedUnpinned) != "" {
		t.Fatalf("exitedUnpinned tile=%v agent=%q, want plain terminal style", hasSessionTile(exitedUnpinned), displayAgent(exitedUnpinned))
	}
	if !hasSessionTile(legacyPinned) || displayAgent(legacyPinned) != "" {
		t.Fatalf("legacyPinned tile=%v agent=%q", hasSessionTile(legacyPinned), displayAgent(legacyPinned))
	}
	if hasSessionTile(shell) {
		t.Fatal("plain shell must not use session tile")
	}

	w.Terminals = []terminalInfo{exitedPinned, exitedUnpinned, legacyPinned, shell}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = exitedPinned.ID

	// 渲染标签栏与侧栏：已固定会话保留原 agent 图标与图钉；未固定会话退回终端样式且保持原标题。
	tt := newTester(func() {
		ui.Column().Children(func() {
			a.tab(w, exitedPinned, 0, true, true)
			a.tab(w, exitedUnpinned, 0, false, true)
			a.tab(w, legacyPinned, 0, false, true)
			a.navSession(*w, exitedPinned, true, nil, nil, "", nil, false)
			a.navSession(*w, exitedUnpinned, false, nil, nil, "", nil, false)
		})
	}, 600, 240)
	tt.Frame()
	if !tt.HasText("1130｜文档｜周报") {
		t.Fatal("expected exited pinned title rendered in tab and sidebar")
	}
	if !tt.HasText("临时排查") {
		t.Fatal("expected exited unpinned title preserved in tab and sidebar")
	}

	// 右键菜单：已固定但退回 shell 仍可取消固定；未固定且退回 shell 不显示「固定」避免超出 settle 后报错。
	labelsOf := func(term terminalInfo) []string {
		var got []string
		mt := newTester(func() {
			pm := newPopMenu(new(int), -1)
			a.sessionMenu(m, pm, term, nil)
			for _, it := range pm.items {
				if it.label != "" {
					got = append(got, it.label)
				}
			}
		}, 400, 300)
		mt.Frame()
		return got
	}
	if got := labelsOf(exitedPinned); !slices.Contains(got, m.TabUnpin()) {
		t.Fatalf("exited pinned session must keep Unpin item, got %v", got)
	}
	if got := labelsOf(exitedUnpinned); slices.Contains(got, m.TabPin()) || slices.Contains(got, m.TabUnpin()) {
		t.Fatalf("exited unpinned session must not show Pin/Unpin item, got %v", got)
	}
}

func TestSessionMenuPinVisibility(t *testing.T) {
	a := previewApp(t)
	m := locales.In("zh-Hans")

	labelsOf := func(term terminalInfo) []string {
		var got []string
		tt := newTester(func() {
			pm := newPopMenu(new(int), -1)
			a.sessionMenu(m, pm, term, nil)
			for _, it := range pm.items {
				if it.label != "" {
					got = append(got, it.label)
				}
			}
		}, 400, 300)
		tt.Frame()
		return got
	}

	agentLabels := labelsOf(terminalInfo{ID: "t1", Agent: "claude", Running: true})
	if !slices.Contains(agentLabels, m.TabPin()) {
		t.Fatalf("expected Pin item for unpinned agent session, got %v", agentLabels)
	}
	pinnedLabels := labelsOf(terminalInfo{ID: "t2", Agent: "claude", Running: true, Pinned: true})
	if !slices.Contains(pinnedLabels, m.TabUnpin()) {
		t.Fatalf("expected Unpin item for pinned agent session, got %v", pinnedLabels)
	}
	shellLabels := labelsOf(terminalInfo{ID: "t3", Running: true})
	if slices.Contains(shellLabels, m.TabPin()) || slices.Contains(shellLabels, m.TabUnpin()) {
		t.Fatalf("shell must not show Pin/Unpin item, got %v", shellLabels)
	}

	// 旧 daemon 未宣告 terminal.pin.v1 时隐藏固定项
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"models.v1"}}
	legacyLabels := labelsOf(terminalInfo{ID: "t4", Agent: "claude", Running: true})
	if slices.Contains(legacyLabels, m.TabPin()) || slices.Contains(legacyLabels, m.TabUnpin()) {
		t.Fatalf("legacy daemon must hide Pin/Unpin item, got %v", legacyLabels)
	}
}

func TestPreviewPinned(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to write preview images")
	}
	a := previewApp(t)
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "t-run", WorkspaceID: w.ID, Agent: "claude", Name: "登录重构", Running: true, Pinned: true},
		{ID: "t-exited-pin", WorkspaceID: w.ID, ExitedAgent: "antigravity", SessionTitle: "1130｜文档｜完善前端周报日报", Running: true, Pinned: true},
		{ID: "t-exited-unpinned", WorkspaceID: w.ID, ExitedAgent: "codex", SessionTitle: "审查技能更新工作区修复", Running: true},
		{ID: "t-parked", WorkspaceID: w.ID, Agent: "codex", Name: "性能优化讨论", SessionID: "sid-parked-1", Dir: w.Path, Pinned: true, Parked: true},
		{ID: "t-normal", WorkspaceID: w.ID, Agent: "antigravity", Name: "临时排查", Running: true},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t-run"
	a.parkedPreview = parkedPreviewView{
		wsID:   w.ID,
		termID: "t-parked",
		detail: &historyDetail{
			Session: history.Session{
				Agent: "codex", ID: "sid-parked-1", Title: "性能优化讨论", Model: "gpt-5.4",
				Cwd: w.Path, Branch: "main", Messages: 2, UpdatedAt: time.Now().Add(-20 * time.Minute),
			},
			Context: &history.Context{Used: 48000, Window: 200000},
			Messages: []history.Message{
				{Seq: 1, Role: "user", Text: "帮我看下侧栏和标签栏固定后怎么省内存？", At: time.Now().Add(-22 * time.Minute)},
				{Seq: 2, Role: "assistant", Text: "关闭已固定标签时结束进程转入 `parked` 休眠态，侧栏保留原位入口，点击先只读展示历史详情，需要继续时点按钮原地恢复。", At: time.Now().Add(-20 * time.Minute)},
			},
		},
	}
	tt := newPreviewTester(a, false)
	tt.Frame()
	savePNG(t, tt, "pinned-preview.png")
	ttDark := newPreviewTester(a, true)
	ttDark.Frame()
	savePNG(t, ttDark, "pinned-preview-dark.png")

	a.clearParkedPreview()
	a.state.CloseNoConfirm = false
	a.askClose(locales.In("zh-Hans"), w.Terminals[len(w.Terminals)-1])
	tt2 := newPreviewTester(a, false)
	tt2.Frame()
	savePNG(t, tt2, "pinned-close-confirm.png")
}
