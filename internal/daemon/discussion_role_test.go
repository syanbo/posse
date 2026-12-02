package daemon

import (
	"strings"
	"testing"

	"posse/internal/agent"
	"posse/internal/store"
	"posse/internal/term"
)

// TestDiscussionOnDemandRoleJoinAndNaturalMentions 验证：
// 1. discussion.post 按需 @ 全局角色（roleIds 或 targets）自动拉入群并排期，重复 @ 复用同一成员；
// 2. 正文自然 @ 提及其他全局角色/群成员时，上下文附上 Collaborators mentioned 编排线索；
// 3. 硬只读角色（Codex readonly）与写入角色同目录并发执行不触发 held，非硬只读（Cursor readonly）仍触发 held；
// 4. SetMemberContextSinceSeq 推进后，后续轮次上下文跳过游标之前的历史消息。
func TestDiscussionOnDemandRoleJoinAndNaturalMentions(t *testing.T) {
	d, w, disc := newDiscDaemon(t)

	// 创建两个全局角色：一个硬只读 Codex 审查官，一个非硬只读 Cursor 调研员，一个普通架构师
	reviewer, err := d.store.SaveRole(store.Role{
		Name:               "Reviewer",
		Description:        "Review code changes strictly in read-only mode",
		Agent:              "codex",
		Permission:         store.RolePermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	cursorRO, err := d.store.SaveRole(store.Role{
		Name:               "CursorRO",
		Description:        "Cursor read-only role without hard sandbox",
		Agent:              "cursor",
		Permission:         store.RolePermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	architect, err := d.store.SaveRole(store.Role{
		Name:        "Architect",
		Description: "Design architecture and write plans",
		Agent:       "claude",
		Permission:  store.RolePermSkip,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 发消息同时 @Architect（自动入群）与 @Reviewer（硬只读自动入群），且正文中自然提及 @CursorRO
	r := call(t, d.discPost, map[string]any{
		"discussion": disc.Key,
		"body":       "please design login flow and consult @CursorRO if needed",
		"targets":    []string{architect.ID},
		"roleIds":    []string{reviewer.ID},
		"clientId":   "c-ondemand-1",
	}).(discPostResult)
	if len(r.Executions) != 2 {
		t.Fatalf("expected 2 executions, got %d", len(r.Executions))
	}
	// 硬只读 Reviewer 与写入者 Architect 在同一目录下应并发进入 running（Reviewer 不被 held）
	xa := waitExec(t, d, r.Executions[0].ID, store.ExecRunning)
	xr := waitExec(t, d, r.Executions[1].ID, store.ExecRunning)

	// 读取 Architect 上下文：应包含自然 @ 的 @CursorRO 线索
	page := call(t, d.discRead, map[string]any{"execution": xa.ID, "caller": xa.Worker}).(store.ContextPage)
	if !strings.Contains(page.Text, "Collaborators mentioned in this request") || !strings.Contains(page.Text, "CursorRO (global role)") {
		t.Fatalf("expected natural @ collaborator hint in context, got:\n%s", page.Text)
	}

	// 2. 同目录再按需 @ 非硬只读 CursorRO：由于 Architect 正在运行，CursorRO 无硬只读隔离必须进入 held
	r2 := call(t, d.discPost, map[string]any{
		"discussion": disc.Key,
		"body":       "check docs",
		"roleIds":    []string{cursorRO.ID},
		"clientId":   "c-ondemand-2",
	}).(discPostResult)
	xc := waitExec(t, d, r2.Executions[0].ID, store.ExecHeld)
	if !strings.HasPrefix(xc.Reason, "concurrent:") {
		t.Fatalf("expected non-hard-readonly cursor role to be held, got %q", xc.Reason)
	}

	// 3. 再次 @Reviewer（通过名字）应复用已有成员，不重复添加
	membersBefore, err := d.store.Members(disc.Key)
	if err != nil {
		t.Fatal(err)
	}
	call(t, d.discAck, map[string]any{"execution": xr.ID, "from": 0, "to": xr.ContextLen, "caller": xr.Worker})
	call(t, d.taskDone, map[string]any{"task": xr.TaskID, "execution": xr.ID, "body": "review done", "caller": xr.Worker})
	if s := d.liveSession(xr.Worker); s != nil {
		d.setAgent(s, term.AgentState{Status: agent.StatusIdle})
	}
	// 推进 Reviewer 的上下文起点游标（模拟飞书 /new），再发新消息时不应带入此前历史
	discNow, err := d.store.Discussion(disc.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.SetMemberContextSinceSeq(xr.Member, discNow.MsgSeq); err != nil {
		t.Fatal(err)
	}
	r3 := call(t, d.discPost, map[string]any{
		"discussion": disc.Key,
		"body":       "fresh round after reset",
		"targets":    []string{"Reviewer"},
		"clientId":   "c-ondemand-3",
	}).(discPostResult)
	membersAfter, err := d.store.Members(disc.Key)
	if err != nil {
		t.Fatal(err)
	}
	if len(membersAfter) != len(membersBefore) {
		t.Fatalf("expected role member reuse, count grew from %d to %d", len(membersBefore), len(membersAfter))
	}
	xr2 := waitExec(t, d, r3.Executions[0].ID, store.ExecRunning)
	page2 := call(t, d.discRead, map[string]any{"execution": xr2.ID, "caller": xr2.Worker}).(store.ContextPage)
	if strings.Contains(page2.Text, "please design login flow") {
		t.Fatalf("context after SetMemberContextSinceSeq leaked old history:\n%s", page2.Text)
	}
	if !strings.Contains(page2.Text, "fresh round after reset") {
		t.Fatalf("missing new request body:\n%s", page2.Text)
	}
}
