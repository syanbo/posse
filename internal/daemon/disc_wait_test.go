package daemon

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"posse/internal/rpc"
	"posse/internal/store"
)

func TestDiscWaitAlreadySettledAndTimeout(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	m := addMember(t, d, disc, "Alice", "claude")
	post := postTo(t, d, disc, "check it", m.ID, "c1")
	x := waitExec(t, d, post.Execution.ID, store.ExecRunning)

	// 先读完上下文并完成回复，再调用 discussion.wait：电平触发必须立即命中，不漏事件
	readAll(t, d, x)
	call(t, d.taskDone, map[string]any{
		"task":      x.TaskID,
		"execution": x.ID,
		"summary":   "done",
		"body":      "all good",
	})

	res := call(t, d.discWait, map[string]any{
		"discussion": disc.Key,
		"executions": []string{x.ID},
		"afterSeq":   post.Message.Seq,
		"until":      "settled",
		"timeoutMs":  2000,
	}).(discWaitResult)
	if res.Matched != "settled" || len(res.Messages) != 1 || res.Messages[0].Body != "all good" {
		t.Fatalf("unexpected wait result: %+v", res)
	}
	if res.Cursor.MsgSeq < res.Messages[0].Seq || res.Cursor.ExecRevs[x.ID] == 0 {
		t.Fatalf("unexpected cursor: %+v", res.Cursor)
	}

	// 超时返回 CodeTimeout 并携带 cursor
	_, err := callErr(d.discWait, map[string]any{
		"discussion": disc.Key,
		"afterSeq":   res.Cursor.MsgSeq,
		"until":      "reply",
		"timeoutMs":  60,
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeTimeout {
		t.Fatalf("expected CodeTimeout, got %v", err)
	}
	var data struct {
		Cursor discWaitCursor `json:"cursor"`
	}
	if err := json.Unmarshal(re.Data, &data); err != nil || data.Cursor.MsgSeq != res.Cursor.MsgSeq {
		t.Fatalf("timeout error data missing cursor: %s (%v)", string(re.Data), err)
	}
}

func TestDiscWaitConcurrentWaitersAndRestart(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	m := addMember(t, d, disc, "Bob", "claude")
	post := postTo(t, d, disc, "run", m.ID, "c2")
	x := waitExec(t, d, post.Execution.ID, store.ExecRunning)

	// 1. 多个并发等待者同时等待，完成后全部唤醒
	const waiters = 3
	results := make(chan discWaitResult, waiters)
	errs := make(chan error, waiters)
	var wg sync.WaitGroup
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := callErr(d.discWait, map[string]any{
				"discussion": disc.Key,
				"executions": []string{x.ID},
				"afterSeq":   post.Message.Seq,
				"until":      "settled",
				"timeoutMs":  5000,
			})
			if err != nil {
				errs <- err
				return
			}
			results <- r.(discWaitResult)
		}()
	}

	time.Sleep(40 * time.Millisecond)
	readAll(t, d, x)
	call(t, d.taskDone, map[string]any{
		"task":      x.TaskID,
		"execution": x.ID,
		"summary":   "ok",
		"body":      "concurrent reply",
	})
	wg.Wait()
	close(errs)
	close(results)
	for err := range errs {
		t.Fatalf("waiter failed: %v", err)
	}
	got := 0
	for r := range results {
		got++
		if r.Matched != "settled" || len(r.Messages) != 1 || r.Messages[0].Body != "concurrent reply" {
			t.Fatalf("unexpected concurrent result: %+v", r)
		}
	}
	if got != waiters {
		t.Fatalf("got %d results, want %d", got, waiters)
	}

	// 2. 等待期间 daemon 退出（markExiting）必须返回 CodeRestarting
	errCh := make(chan error, 1)
	go func() {
		_, err := callErr(d.discWait, map[string]any{
			"discussion": disc.Key,
			"afterSeq":   disc.MsgSeq + 10,
			"until":      "reply",
			"timeoutMs":  5000,
		})
		errCh <- err
	}()
	time.Sleep(30 * time.Millisecond)
	d.markExiting()
	select {
	case err := <-errCh:
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeRestarting {
			t.Fatalf("expected CodeRestarting on daemon exit, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("discWait did not abort on daemon exit")
	}
}

func TestDiscWaitMirrorDiscussion(t *testing.T) {
	d, _, _ := newDiscDaemon(t)
	now := time.Now()
	mirrorKey := "remote_host_1:d_mirror"
	if err := d.store.CreateMirror(store.Discussion{
		Key:       mirrorKey,
		Host:      "remote_host_1",
		LocalID:   "d_mirror",
		Title:     "Mirror Room",
		Status:    store.DiscussionActive,
		CreatedAt: now,
	}, store.Joined{
		Room:       mirrorKey,
		Host:       "remote_host_1",
		HostName:   "Host",
		State:      store.JoinedActive,
		Generation: 1,
		JoinedAt:   now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}
	// 等待 mirror 讨论通过 ApplySync 同步进来新回复
	resCh := make(chan any, 1)
	errCh := make(chan error, 1)
	go func() {
		r, err := callErr(d.discWait, map[string]any{
			"discussion": mirrorKey,
			"afterSeq":   0,
			"until":      "reply",
			"timeoutMs":  3000,
		})
		if err != nil {
			errCh <- err
			return
		}
		resCh <- r
	}()

	time.Sleep(40 * time.Millisecond)
	if _, err := d.store.ApplySync(mirrorKey, "viewer", store.SyncBatch{
		Rev: 2,
		Messages: []store.DiscMessage{{
			ID:         "msg_sync_1",
			Discussion: mirrorKey,
			Seq:        1,
			Rev:        2,
			Kind:       store.DiscReply,
			AuthorName: "RemoteBot",
			Body:       "synced reply",
			CreatedAt:  now,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	d.taskNotify()

	select {
	case err := <-errCh:
		t.Fatalf("mirror wait error: %v", err)
	case r := <-resCh:
		wr := r.(discWaitResult)
		if wr.Matched != "reply" || len(wr.Messages) != 1 || wr.Messages[0].Body != "synced reply" {
			t.Fatalf("unexpected mirror wait result: %+v", wr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mirror reply")
	}
}

func TestDiscWaitPermissionHold(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	m := addMember(t, d, disc, "Carol", "claude")
	post := postTo(t, d, disc, "edit file", m.ID, "c3")
	x := waitExec(t, d, post.Execution.ID, store.ExecRunning)

	req := PermRequest{
		ID:         "perm_disc_wait_1",
		TerminalID: x.Worker,
		Agent:      "claude",
		Tool:       "Bash",
		Summary:    "git status",
		CreatedAt:  time.Now(),
	}
	d.perms.mu.Lock()
	if d.perms.waits == nil {
		d.perms.waits = map[string]*permWaiter{}
	}
	d.perms.waits[req.ID] = &permWaiter{req: req, ch: make(chan permOutcome, 1), isDiscussion: true}
	d.perms.mu.Unlock()
	d.taskNotify()

	res := call(t, d.discWait, map[string]any{
		"discussion": disc.Key,
		"executions": []string{x.ID},
		"afterSeq":   post.Message.Seq,
		"until":      "settled",
		"timeoutMs":  1000,
	}).(discWaitResult)
	if res.Matched != "permission" || len(res.Permissions) != 1 || res.Permissions[0].ID != req.ID {
		t.Fatalf("expected permission match, got %+v", res)
	}
}
