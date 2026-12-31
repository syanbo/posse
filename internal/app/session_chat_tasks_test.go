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

	// 2. 写入运行中任务（含 1 个未落盘兜底计数）：默认单行折叠，显示运行总数与首条命令。
	exitCode := 1
	startedAt := time.Date(2026, 12, 31, 21, 33, 1, 0, time.Local).UnixMilli()
	cv.store.set(func(st *chatStoreState) {
		st.Todos = []history.TodoItem{
			{Content: "核对公网 role_sync 入口", Status: "completed"},
			{Content: "输出最终方案", Status: "completed"},
		}
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 3,
			Items: []rpc.SessionChatTask{
				{ID: "t-1", Kind: "daemon", Status: "running", Command: "cd /Users/tianshui/www/kada-platform/examples/web-merchant-pilot/web && npm run dev -- --force", StartedAtMs: startedAt},
				{ID: "t-2", Kind: "cron", Status: "running", Command: "*/5 * * * * · health check", StartedAtMs: startedAt},
				{ID: "t-3", Kind: "shell", Status: "failed", Command: "go test ./...", StartedAtMs: startedAt, ExitCode: &exitCode},
			},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "01_collapsed.png"))
	}

	wantBadge := m.ChatTasksRunningBadge(3)
	if !tt.HasText(wantBadge) {
		t.Fatalf("expected running badge %q, got texts=%v", wantBadge, tt.Texts())
	}
	if tt.HasText(m.ChatTaskKindCron()) {
		t.Fatalf("expected tasks bar collapsed by default, got texts=%v", tt.Texts())
	}

	// 3. 点击头部展开，展示各任务类型、命令、失败退出码与未落盘兜底行。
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
		"cd /Users/tianshui/www/kada-platform/examples/web-merchant-pilot/web && npm run dev -- --force",
		m.ChatTaskStatusExitCode(1),
		m.ChatTasksMoreUntracked(1),
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected expanded tasks bar to contain %q, texts=%v", want, tt.Texts())
		}
	}

	// 4. 全部结束后自动折起。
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
	if !cv.bgTasksCollapsed || !tt.HasText(m.ChatTasksAllEnded(1)) {
		t.Fatalf("expected auto-collapse on all ended: collapsed=%v texts=%v", cv.bgTasksCollapsed, tt.Texts())
	}

	// 5. 点击隐藏后按签名消失；新任务到达后签名变化，自动恢复显示。
	if err := tt.Click(m.ChatTasksDismiss()); err != nil {
		t.Fatalf("dismiss tasks bar: %v", err)
	}
	settle(tt)
	if tt.HasText(m.ChatTasksAllEnded(1)) {
		t.Fatalf("expected tasks bar dismissed, texts=%v", tt.Texts())
	}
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
