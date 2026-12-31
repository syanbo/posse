package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func TestChatTasksBarExpandDismissAutoCollapseAndTerminalFlip(t *testing.T) {
	a, cv, _ := setupFooterControlsApp(t, "antigravity", agent.StatusIdle, &rpc.SessionChatMeta{
		Agent:      "antigravity",
		Model:      "gemini-neon-high",
		Permission: agent.PermissionAsk,
	}, nil)
	w := a.workspace(a.selected)
	w.Terminals = append(w.Terminals, terminalInfo{
		ID: "t2", WorkspaceID: w.ID, Agent: "antigravity", Title: "Worker", Running: true,
	})
	a.indexWorkspaces()
	a.setCardMode("t1", true)
	m := locales.In("zh-Hans")
	shotDir := os.Getenv("POSSE_TASKS_PREVIEW_DIR")

	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			c := ui.Current()
			ui.Column().Style(style.Width(style.Fill), style.Padding(24), style.Gap(8)).Children(func() {
				if shotDir != "" {
					a.chatTodoBar(c, "t1", cv)
				}
				a.chatTasksBar(c, "t1", cv)
			})
		})
	}, 960, 520)
	settle(tt)

	// 1. 空状态不渲染任何后台任务条。
	if len(tt.Texts()) != 0 {
		t.Fatalf("expected empty bar when no tasks, got texts=%v", tt.Texts())
	}

	// 2. 写入运行中任务（含守护进程、定时任务、派发 worker 与 1 个未落盘兜底计数）：默认单行折叠，显示运行总数与首条命令。
	startedAt := time.Date(2026, 12, 31, 21, 33, 1, 0, time.Local).UnixMilli()
	cv.store.set(func(st *chatStoreState) {
		st.Todos = []history.TodoItem{
			{Content: "核对公网 role_sync 入口", Status: "completed"},
			{Content: "输出最终方案", Status: "completed"},
		}
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 4,
			Items: []rpc.SessionChatTask{
				{ID: "t-1", Kind: "daemon", Status: "running", Command: "cd /Users/tianshui/www/kada-platform/examples/web-merchant-pilot/web && npm run dev -- --force", StartedAtMs: startedAt},
				{ID: "t-2", Kind: "cron", Status: "running", Command: "*/5 * * * * · health check", StartedAtMs: startedAt},
				{ID: "worker:k_1", Kind: "worker", Status: "running", Command: "antigravity · carbon · 审查代码", TerminalID: "t2", StartedAtMs: startedAt},
			},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "01_collapsed.png"))
	}

	wantBadge := m.ChatTasksRunningBadge(4)
	if !tt.HasText(wantBadge) {
		t.Fatalf("expected running badge %q, got texts=%v", wantBadge, tt.Texts())
	}
	if tt.HasText(m.ChatTaskKindCron()) {
		t.Fatalf("expected tasks bar collapsed by default, got texts=%v", tt.Texts())
	}

	// 3. 点击头部展开，展示各任务类型（含派发 worker）、命令与未落盘兜底行。
	if err := tt.Click(wantBadge); err != nil {
		t.Fatalf("expand tasks bar: %v", err)
	}
	settle(tt)
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "02_expanded.png"))
	}
	for _, want := range []string{
		m.ChatTaskKindDaemon(),
		m.ChatTaskKindCron(),
		m.ChatTaskKindWorker(),
		"cd /Users/tianshui/www/kada-platform/examples/web-merchant-pilot/web && npm run dev -- --force",
		"antigravity · carbon · 审查代码",
		m.ChatTasksMoreUntracked(1),
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected expanded tasks bar to contain %q, texts=%v", want, tt.Texts())
		}
	}

	// 3b. 点击派发 worker 行必须立即切换到目标终端并触发 markDirty() 重绘，不能停留在原画面。
	revBeforeClick := a.sigs.rev.Peek()
	if err := tt.Click("antigravity · carbon · 审查代码"); err != nil {
		t.Fatalf("click worker row: %v", err)
	}
	settle(tt)
	if a.activeTerm[w.ID] != "t2" {
		t.Fatalf("clicking worker row did not switch activeTerm to t2, got %q", a.activeTerm[w.ID])
	}
	if a.sigs.rev.Peek() <= revBeforeClick {
		t.Fatalf("clicking worker row did not call markDirty() to redraw UI: rev=%d -> %d", revBeforeClick, a.sigs.rev.Peek())
	}
	a.activeTerm[w.ID] = "t1"

	// 4. 全部结束后（RunningCount=0）与终端 /tasks 一致直接隐藏，不残留「已结束（N）」历史计数。
	cv.store.set(func(st *chatStoreState) {
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 0,
			Items: []rpc.SessionChatTask{
				{ID: "t-1", Kind: "daemon", Status: "stopped", Command: "npm run dev -- --force", StartedAtMs: startedAt},
			},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	if tt.HasText(m.ChatTasksAllEnded(1)) || tt.HasText(m.ChatTasksRunningBadge(1)) {
		t.Fatalf("expected tasks bar hidden when no running tasks, texts=%v", tt.Texts())
	}

	// 5. 新运行中任务到达后自动重新显示；点隐藏按签名消失，再来新任务后恢复显示。
	cv.store.set(func(st *chatStoreState) {
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 1,
			Items: []rpc.SessionChatTask{
				{ID: "t-4", Kind: "shell", Status: "running", Command: "vite --port 5173", StartedAtMs: startedAt},
			},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	if !tt.HasText(m.ChatTasksRunningBadge(1)) {
		t.Fatalf("expected tasks bar to appear for running task, texts=%v", tt.Texts())
	}
	if err := tt.Click(m.ChatTasksDismiss()); err != nil {
		t.Fatalf("dismiss tasks bar: %v", err)
	}
	settle(tt)
	if tt.HasText(m.ChatTasksRunningBadge(1)) {
		t.Fatalf("expected tasks bar dismissed, texts=%v", tt.Texts())
	}
	cv.store.set(func(st *chatStoreState) {
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 1,
			Items: []rpc.SessionChatTask{
				{ID: "t-5", Kind: "daemon", Status: "running", Command: "npm run preview -- --port 19201", StartedAtMs: startedAt},
			},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	if !tt.HasText(m.ChatTasksRunningBadge(1)) {
		t.Fatalf("expected tasks bar to reappear on new task signature, texts=%v", tt.Texts())
	}

	// 6. 点击终端按钮翻转回终端视图（A 面）。
	if err := tt.Click(m.ChatTasksOpenInTerminal()); err != nil {
		t.Fatalf("click open in terminal: %v", err)
	}
	settle(tt)
	if a.isCardMode("t1") {
		t.Fatalf("expected card mode turned off after clicking terminal button")
	}
	if u := tt.Untracked(); len(u) != 0 {
		t.Fatalf("chatTasksBar triggered untracked reactive reads: %v", u)
	}
}
