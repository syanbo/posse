package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/rpc"
)

func localDiscussionFixture(t *testing.T, handlers map[string]rpc.Handler) (*hostViews, *app, *app, *fakeDaemon, *fakeDaemon) {
	t.Helper()
	v, a, b := hostViewsFixture(t)
	local, c := startFakeDaemon(t, handlers)
	a.c = c
	remote, c := startFakeDaemon(t, map[string]rpc.Handler{
		"desktop.status": func(context.Context, json.RawMessage) (any, error) {
			return rpc.DesktopState{InstanceID: "remote", Epoch: 1}, nil
		},
		"desktop.call": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p rpc.DesktopCall
			if err := rpc.Decode(raw, &p); err != nil {
				return nil, err
			}
			switch p.Method {
			case "project.list":
				return []project{{ID: "remote-p", Name: "Remote project"}}, nil
			case "daemon.status":
				return daemonStatus{}, nil
			case "workspace.list":
				return []workspace{{ID: "remote-w", ProjectID: "remote-p", Kind: "main", Path: "/remote/project"}}, nil
			case "task.list":
				return []taskInfo{}, nil
			default:
				return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected remote method")
			}
		},
	})
	c.Remote = true
	b.c = c
	v.activate("remote")
	if err := b.host.connect(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if b.host.snapshot().Controlled {
		t.Fatal("remote fixture unexpectedly controls the host")
	}
	return v, a, b, local, remote
}

func assertNoRemoteDiscussion(t *testing.T, remote *fakeDaemon, attachment string) {
	t.Helper()
	remote.mu.Lock()
	defer remote.mu.Unlock()
	for _, c := range remote.calls {
		method := c.method
		if c.method == "desktop.call" {
			method, _ = c.params["method"].(string)
		}
		raw, err := json.Marshal(c.params)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(method, "discussion.") || attachment != "" && strings.Contains(string(raw), attachment) {
			t.Fatalf("local discussion reached remote: %s %s", method, raw)
		}
	}
}

func TestDiscussionLocalPollWhileRemoteDisplayed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, a, b, local, remote := localDiscussionFixture(t, map[string]rpc.Handler{
		"discussion.list": func(context.Context, json.RawMessage) (any, error) {
			cancel()
			return discList{Seq: 8, Self: "local", Items: []discSummary{{Key: "room", Lark: true, MsgSeq: 7, Last: &discMessage{Kind: "reply", Seq: 7}}}}, nil
		},
	})
	a.state.DiscRead = map[string]int64{"room": 3}
	a.disc.sel, a.selected = "room", discTabKey("room")
	a.setWantedDisc("room", 1)
	// 即使隐藏对象留下旧详情意图，后台轮询也只能取列表。
	a.poll(ctx)
	a.runPending()
	b.runPending()
	if _, ok := local.find("discussion.list"); !ok || a.discSeq.Load() != 8 || len(a.disc.list) != 1 {
		t.Fatalf("local list did not update: seq=%d list=%+v", a.discSeq.Load(), a.disc.list)
	}
	if _, ok := local.find("discussion.show"); ok {
		t.Fatal("hidden discussion polled details")
	}
	if _, unread := a.discCounts(); unread != 1 || a.discUnread(a.disc.list[0]) != 4 {
		t.Fatalf("local unread not updated: discussions=%d", unread)
	}
	if len(b.disc.list) != 0 || b.discSeq.Load() != 0 || b.discLoaded || len(b.state.DiscRead) != 0 {
		t.Fatal("local discussion result entered remote app")
	}
	if len(b.projects) != 1 || b.projects[0].ID != "remote-p" || a.lastPoll != nil {
		t.Fatal("workspace poll did not stay with remote app")
	}
	assertNoRemoteDiscussion(t, remote, "")
}

func TestDiscussionLocalCallsIgnoreRemoteViewer(t *testing.T) {
	methods := []string{"discussion.post", "discussion.answer", "discussion.attachments", "discussion.search", "discussion.update", "discussion.archive", "discussion.member.update"}
	handlers := map[string]rpc.Handler{}
	for _, method := range methods {
		handlers[method] = func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	}
	_, a, b, local, remote := localDiscussionFixture(t, handlers)
	path := filepath.Join(t.TempDir(), "local-attachment.png")
	for _, method := range methods {
		err := b.discussionRequest().call(method, map[string]any{"discussion": "room", "attachments": []map[string]string{{"path": path}}}, nil, time.Second)
		if err != nil {
			t.Fatalf("%s rejected through remote viewer: %v", method, err)
		}
		if p, ok := local.find(method); !ok || !strings.Contains(string(discussionJSON(t, p)), path) {
			t.Fatalf("%s did not reach local client with its attachment", method)
		}
	}
	if b.discussionRequest().app != a || b.discussionRequest().client != a.c || a.c.Desktop != nil {
		t.Fatal("discussion request borrowed remote or desktop identity")
	}
	assertNoRemoteDiscussion(t, remote, path)
}

func discussionJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDiscussionLocalDraftAndAttachmentSurviveHostSwitch(t *testing.T) {
	v, a, b, local, remote := localDiscussionFixture(t, map[string]rpc.Handler{
		"discussion.list": func(context.Context, json.RawMessage) (any, error) { return discList{}, nil },
	})
	v.activate(localHostID)
	switchDraft(a, "room")
	a.selected = discTabKey("room")
	path := filepath.Join(t.TempDir(), "local.png")
	if err := os.WriteFile(path, []byte("attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.disc.text, a.disc.atts = "local draft", []string{path}
	a.state.DiscRead = map[string]int64{"room": 4}
	v.activate("remote")
	if key, _ := a.wantedDisc(); key != "" {
		t.Fatal("leaving local discussion retained detail subscription")
	}
	if err := b.host.connect(context.Background(), b.c); err != nil {
		t.Fatal(err)
	}
	b.sendDiscMessage("room", map[string]any{"discussion": "room", "body": "local draft", "attachments": []map[string]string{{"path": path}}})
	waitDraftUpdate(t, a, func() bool { return !a.disc.sending })
	if p, ok := local.find("discussion.post"); !ok || !strings.Contains(string(discussionJSON(t, p)), path) {
		t.Fatal("send from remote app did not use local attachment/client")
	}
	v.activate(localHostID)
	if a.disc.text != "local draft" || !slices.Equal(a.disc.atts, []string{path}) || a.state.DiscRead["room"] != 4 {
		t.Fatalf("host switch lost local draft/read state: %+v", a.disc.discDraft)
	}
	if b.disc.text != "" || len(b.disc.atts) != 0 || b.disc.sending || len(b.state.DiscRead) != 0 {
		t.Fatal("remote app inherited local draft/read state")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("switch removed local attachment: %v", err)
	}
	assertNoRemoteDiscussion(t, remote, path)
}

func TestDiscussionLocalRequestExpiresOnViewChange(t *testing.T) {
	var seq atomic.Int64
	seq.Store(4)
	v, a, b, local, _ := localDiscussionFixture(t, map[string]rpc.Handler{
		"discussion.list": func(context.Context, json.RawMessage) (any, error) {
			return discList{Seq: seq.Load(), Items: []discSummary{{Key: "room"}}}, nil
		},
	})
	old := b.discussionRequest()
	old.refreshDiscussions()
	old.update(func() { a.disc.search = "hidden result" })
	a.runPending()
	if len(a.disc.list) != 1 || a.disc.search != "" {
		t.Fatal("hidden request applied more than the local list")
	}
	seq.Store(5)
	old.refreshDiscussions()
	v.activate(localHostID)
	v.activate("remote")
	a.disc.list = nil
	a.runPending()
	if a.disc.list != nil {
		t.Fatal("queued old generation list survived switching back")
	}
	before := local.count()
	if err := old.call("discussion.post", nil, nil, time.Second); !errors.Is(err, context.Canceled) || local.count() != before {
		t.Fatalf("expired write reached local client: %v", err)
	}
	b.discussionRequest().refreshDiscussions()
	a.runPending()
	if len(a.disc.list) != 1 {
		t.Fatal("new view generation failed to reapply identical list")
	}
	v.activate(localHostID)
	r := a.discussionRequest()
	r.update(func() { a.disc.search = "old intent" })
	a.setWantedDisc("another", 0)
	a.runPending()
	if a.disc.search != "" {
		t.Fatal("expired discussion intent applied a result")
	}
}

func TestDiscussionLocalLateRemotePollCannotChangeDiscussions(t *testing.T) {
	v, a, b, _, remote := localDiscussionFixture(t, nil)
	a.disc.list = []discSummary{{Key: "room", Title: "Local", MsgSeq: 5}}
	a.discSeq.Store(5)
	before := slices.Clone(a.disc.list)
	b.refresh()
	v.activate(localHostID)
	b.runPending()
	a.runPending()
	if !reflect.DeepEqual(a.disc.list, before) || a.discSeq.Load() != 5 || b.discLoaded {
		t.Fatal("late remote workspace result changed local discussions")
	}
	assertNoRemoteDiscussion(t, remote, "")
}

// TestDiscussionLocalNewPhase3RPCsIgnoreRemoteViewer 验证阶段 3 全部机器人新 RPC（预发送队列 5 接口、软停、
// 离线上下文明细 session.chat.context、已结束任务 task.show 与终端速览 terminal.read）即使从远端视图发起，
// 也严格走本机 windowOwner().discussionRequest()，零漏发到远端主机。
func TestDiscussionLocalNewPhase3RPCsIgnoreRemoteViewer(t *testing.T) {
	methods := []string{
		"discussion.queue.enqueue",
		"discussion.queue.recall",
		"discussion.queue.remove",
		"discussion.queue.sendNow",
		"discussion.queue.resume",
		"discussion.stop",
		"session.chat.context",
		"task.show",
		"terminal.read",
	}
	reportPath := filepath.Join(t.TempDir(), "remote-return-report.md")
	if err := os.WriteFile(reportPath, []byte("# 远端切回子任务报告\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handlers := map[string]rpc.Handler{}
	for _, method := range methods {
		m := method
		handlers[m] = func(context.Context, json.RawMessage) (any, error) {
			switch m {
			case "session.chat.context":
				return rpc.SessionChatContextResult{Known: true, TotalTokens: 12000, MaxTokens: 200000}, nil
			case "task.show":
				return map[string]any{"id": "k_11223344", "workspaceId": "w_local", "status": "done", "report": reportPath}, nil
			case "terminal.read":
				return map[string]any{"lines": []string{"ok"}}, nil
			case "discussion.queue.recall":
				return map[string]any{"discussion": "room", "recalledToken": "tok_local", "item": map[string]any{"id": "dq_1", "body": "recalled"}, "queuedDrafts": []any{}}, nil
			default:
				return map[string]any{"discussion": "room", "queuedDrafts": []any{}}, nil
			}
		}
	}
	v, a, b, local, remote := localDiscussionFixture(t, handlers)
	a.workspaces = []workspace{{
		ID:        "w_local",
		ProjectID: "p_local",
		Name:      "main",
		Path:      t.TempDir(),
		Terminals: []terminalInfo{{ID: "t_sub_live", WorkspaceID: "w_local", Agent: "codex", Running: true}},
	}}
	a.indexWorkspaces()
	a.disc.sel = "room"
	a.disc.d = &discDetail{
		key:  "room",
		info: discSummary{Key: "room", Status: "active"},
		execs: map[string]discExec{
			"x_run": {ID: "x_run", Member: "mb1", State: "running", Worker: "t_local"},
		},
	}

	// 1. 直接经远端 viewer 的 discussionRequest() 调用全部新方法，均必须命中 local 且零漏发到 remote
	for _, method := range methods {
		err := b.discussionRequest().call(method, map[string]any{"discussion": "room", "id": "dq_1", "execution": "x_run", "member": "mb1", "task": "k_11223344", "terminal": "t_local"}, nil, time.Second)
		if err != nil {
			t.Fatalf("%s failed through remote viewer discussionRequest: %v", method, err)
		}
		if _, ok := local.find(method); !ok {
			t.Fatalf("%s did not reach local daemon", method)
		}
	}

	// 2. 通过高层业务入口从远端 viewer b 触发队列、软停、上下文与已结束任务查询，确认全部隔离在 local
	local.mu.Lock()
	local.calls = nil
	local.mu.Unlock()

	ds := a.discDockFor("room")
	b.enqueueDiscMessage("room", map[string]any{"discussion": "room", "body": "queued"}, true)
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("discussion.queue.enqueue"); return ok })

	b.recallDiscQueueItem("room", ds, "dq_1")
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("discussion.queue.recall"); return ok })

	b.removeDiscQueueItem("room", ds, "dq_1", "a_1")
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("discussion.queue.remove"); return ok })

	b.sendNowDiscQueueItem("room", ds, "dq_1")
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("discussion.queue.sendNow"); return ok })

	b.resumeDiscQueue("room", ds)
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("discussion.queue.resume"); return ok })

	b.stopDiscActiveExec("room", a.disc.d, ds)
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("discussion.stop"); return ok })

	b.fetchDiscContextBreakdown("room", "mb1", "", ds, false)
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("session.chat.context"); return ok })

	b.openDiscTermPeek("room", "w_local", "t_local", ds)
	waitDraftUpdate(t, a, func() bool { _, ok := local.find("terminal.read"); return ok })

	// 普通剪贴板分支（非终端、非 worker）不应切离远端主机视图
	b.openDiscTaskItem(nil, "room", chatTaskItemView{ID: "bash:cmd_1", Kind: "bash", Command: "echo hi"})
	if a.displayed() != b {
		t.Fatalf("clipboard fallback unexpectedly switched host view away from remote")
	}

	// P1-1：远端主机视图下点击已结束 worker 任务，必须先切回本机视图（a.displayed() == a），
	// 使 q.update（r.current()）与 openPreviewFile 真正生效并打开目标报告预览 Tab。
	b.openDiscTaskItem(nil, "room", chatTaskItemView{ID: "worker:k_11223344", Kind: "worker", Status: "completed"})
	if a.displayed() != a {
		t.Fatalf("clicking ended worker from remote did not switch back to local host view")
	}
	waitDraftUpdate(t, a, func() bool {
		_, ok := local.find("task.show")
		return ok && a.selected == previewBoardID && a.preview != nil && a.preview.cur != nil && a.preview.cur.path == filepath.Clean(reportPath)
	})

	// P1-1：远端主机视图下点击存活外派子 worker 终端，必须切回本机视图并跳转到本机工作区终端
	v.activate("remote")
	if a.displayed() != b {
		t.Fatal("failed to reactivate remote view")
	}
	b.openDiscTaskItem(nil, "room", chatTaskItemView{ID: "worker:k_live", Kind: "worker", Status: "running", TerminalID: "t_sub_live"})
	if a.displayed() != a || a.selected != "w_local" {
		t.Fatalf("clicking live worker from remote did not return local & open workspace: displayedLocal=%v selected=%q", a.displayed() == a, a.selected)
	}

	// P1-1：远端主机视图下调用 openDiscWorkerTerminal（终端速览「在终端中处理」入口）同样切回本机视图
	v.activate("remote")
	a.selected = ""
	b.openDiscWorkerTerminal("w_local", "t_sub_live")
	if a.displayed() != a || a.selected != "w_local" {
		t.Fatalf("openDiscWorkerTerminal from remote did not return local & open workspace: displayedLocal=%v selected=%q", a.displayed() == a, a.selected)
	}

	// 核对远端 daemon 未收到任何讨论/队列/上下文/任务/终端速览调用
	assertNoRemoteDiscussion(t, remote, "")
	remote.mu.Lock()
	defer remote.mu.Unlock()
	for _, c := range remote.calls {
		method := c.method
		if c.method == "desktop.call" {
			method, _ = c.params["method"].(string)
		}
		if method == "session.chat.context" || method == "task.show" || method == "terminal.read" {
			t.Fatalf("local discussion helper leaked %s to remote daemon", method)
		}
	}
}
