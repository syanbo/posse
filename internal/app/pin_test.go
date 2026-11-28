package app

import (
	"context"
	"os"
	"slices"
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
	m := L(nil)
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

	// 3. SSH 查看态渲染休眠预览与菜单必须安静（绝不写 a.err）且隐藏写操作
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
	m := locales.In("zh-Hans")
	tt2 := newTester(func(c *ui.Context) {
		a.parkedSessionPreview(c, w, w.Terminals[1])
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
	if tt2.HasText(m.HistoryContinueInPosse()) || tt2.HasText(m.TabUnpin()) {
		t.Fatal("viewer parked preview must hide Continue and Unpin buttons")
	}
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

	// 3. 已固定的运行中 Agent 会话：两按钮确认框，正文说明会保留在侧栏
	pinned := terminalInfo{ID: "t2", Agent: "claude", Running: true, Pinned: true}
	a.askClose(m, pinned)
	if !a.confirming || a.confirmAltDo != nil || a.confirmBody != m.AppClosePinnedBody() {
		t.Fatalf("pinned close confirm = alt:%v body:%q", a.confirmAltDo != nil, a.confirmBody)
	}

	// 4. 普通 Shell：保持原两按钮与原文案
	shell := terminalInfo{ID: "t3", Running: true}
	a.askClose(m, shell)
	if !a.confirming || a.confirmAltDo != nil || a.confirmBody != m.AppCloseBody() {
		t.Fatalf("shell close confirm = alt:%v body:%q", a.confirmAltDo != nil, a.confirmBody)
	}
}

func TestSessionMenuPinVisibility(t *testing.T) {
	a := previewApp(t)
	m := locales.In("zh-Hans")

	labelsOf := func(term terminalInfo) []string {
		var got []string
		tt := newTester(func(c *ui.Context) {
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
				Agent: "codex", ID: "sid-parked-1", Title: "性能优化讨论",
				Cwd: w.Path, Branch: "main", Messages: 2, UpdatedAt: time.Now().Add(-20 * time.Minute),
			},
			Messages: []history.Message{
				{Seq: 1, Role: "user", Text: "帮我看下侧栏和标签栏固定后怎么省内存？", At: time.Now().Add(-22 * time.Minute)},
				{Seq: 2, Role: "assistant", Text: "关闭已固定标签时结束进程转入 `parked` 休眠态，侧栏保留原位入口，点击先只读展示历史详情，需要继续时点按钮原地恢复。", At: time.Now().Add(-20 * time.Minute)},
			},
		},
	}
	tt := newPreviewTester(a, false)
	tt.Frame()
	savePNG(t, tt, "pinned-preview.png")

	a.clearParkedPreview()
	a.state.CloseNoConfirm = false
	a.askClose(locales.In("zh-Hans"), w.Terminals[2])
	tt2 := newPreviewTester(a, false)
	tt2.Frame()
	savePNG(t, tt2, "pinned-close-confirm.png")
}
