package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openDiscQueueTestStore(t *testing.T) (*Store, Discussion, Member, Member) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now()
	if err := s.AddProject(Project{ID: "p_1", Name: "demo", Path: t.TempDir(), Kind: "folder", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspace(Workspace{ID: "w_1", ProjectID: "p_1", Name: "main", Path: t.TempDir(), Kind: "main", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	d := Discussion{
		Key:         "host/d_q1",
		Host:        "host",
		LocalID:     "d_q1",
		Title:       "Queue Test",
		ProjectID:   "p_1",
		ProjectName: "demo",
		ProjectPath: "/tmp/demo",
		WorkspaceID: "w_1",
		CreatedAt:   now,
	}
	if _, err := s.CreateDiscussion(d, ""); err != nil {
		t.Fatal(err)
	}
	m1 := Member{ID: "mb_1", Discussion: d.Key, Name: "Alice", Agent: "claude", WorkspaceID: "w_1", CreatedAt: now}
	m2 := Member{ID: "mb_2", Discussion: d.Key, Name: "Bob", Agent: "codex", WorkspaceID: "w_1", CreatedAt: now}
	if _, _, err := s.AddMemberOnce(m1, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddMemberOnce(m2, ""); err != nil {
		t.Fatal(err)
	}
	gotD, err := s.Discussion(d.Key)
	if err != nil {
		t.Fatal(err)
	}
	gotM1, _ := s.Member(m1.ID)
	gotM2, _ := s.Member(m2.ID)
	return s, gotD, gotM1, gotM2
}

func TestDiscQueueCRUDIdempotencyAndSeqBump(t *testing.T) {
	s, d, m1, _ := openDiscQueueTestStore(t)
	seq0, err := s.DiscussionSeq()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	att := Attachment{ID: "a_11111111", Name: "shot.png", Path: filepath.Join(AttachmentDir(d.LocalID), "a_11111111", "shot.png"), Size: 12}

	q1, dup, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion:  d.Key,
		ClientID:    "cid-1",
		Target:      m1.ID,
		Body:        "first draft",
		Attachments: []Attachment{att},
		SyncToLark:  true,
		At:          now,
	})
	if err != nil || dup {
		t.Fatalf("EnqueueDiscMessage 1 = (%+v, dup=%v, err=%v)", q1, dup, err)
	}
	seq1, _ := s.DiscussionSeq()
	if seq1 <= seq0 {
		t.Fatalf("DiscussionSeq did not advance on enqueue: %d -> %d", seq0, seq1)
	}

	// 同 client_id 幂等去重
	q1Dup, dup, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion: d.Key,
		ClientID:   "cid-1",
		Target:     m1.ID,
		Body:       "first draft",
		At:         now.Add(time.Second),
	})
	if err != nil || !dup || q1Dup.ID != q1.ID {
		t.Fatalf("expected idempotent dedup (%s), got (%+v, dup=%v, err=%v)", q1.ID, q1Dup, dup, err)
	}

	q2, dup, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion: d.Key,
		ClientID:   "cid-2",
		Target:     m1.ID,
		Body:       "second draft",
		At:         now.Add(2 * time.Second),
	})
	if err != nil || dup {
		t.Fatalf("EnqueueDiscMessage 2: %v", err)
	}
	list, err := s.ListQueuedDiscMessages(d.Key)
	if err != nil || len(list) != 2 || list[0].ID != q1.ID || list[1].ID != q2.ID {
		t.Fatalf("unexpected queue order: %+v err=%v", list, err)
	}
	if !list[0].SyncToLark || len(list[0].Attachments) != 1 || list[0].Attachments[0].ID != att.ID {
		t.Fatalf("unexpected draft metadata: %+v", list[0])
	}
}

func TestDiscQueueRecallPromoteConcurrentCAS(t *testing.T) {
	s, d, m1, _ := openDiscQueueTestStore(t)
	for i := range 8 {
		q, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
			Discussion: d.Key,
			Target:     m1.ID,
			Body:       "race draft",
			At:         time.Now(),
		})
		if err != nil {
			t.Fatalf("iter %d enqueue: %v", i, err)
		}
		var (
			wg         sync.WaitGroup
			recallErr  error
			promoteErr error
			recalled   DiscQueuedMessage
			promoted   PromoteDiscQueuedResult
		)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			recalled, recallErr = s.RecallDiscQueuedMessage(d.Key, q.ID, time.Now())
		}()
		go func() {
			defer wg.Done()
			<-start
			promoted, promoteErr = s.PromoteDiscQueuedMessage(PromoteDiscQueuedInput{
				Discussion: d.Key,
				QueueID:    q.ID,
				At:         time.Now(),
			})
		}()
		close(start)
		wg.Wait()

		switch {
		case recallErr == nil && promoteErr != nil:
			if !errors.Is(promoteErr, ErrConflict) {
				t.Fatalf("iter %d: recall won, expected promote ErrConflict, got %v", i, promoteErr)
			}
			if recalled.State != DiscQueueStateRecalled || recalled.RecalledToken == "" || recalled.RecalledAt == nil {
				t.Fatalf("iter %d: bad recalled result: %+v", i, recalled)
			}
		case promoteErr == nil && recallErr != nil:
			if !errors.Is(recallErr, ErrConflict) {
				t.Fatalf("iter %d: promote won, expected recall ErrConflict, got %v", i, recallErr)
			}
			if !IsUnmergeableClientID(promoted.Message.ClientID) {
				t.Fatalf("iter %d: promoted clientId %q not unmergeable", i, promoted.Message.ClientID)
			}
		default:
			t.Fatalf("iter %d: CAS violated! recallErr=%v promoteErr=%v", i, recallErr, promoteErr)
		}
	}
}

func TestDiscQueueRemoveSingleAttachmentAndRefCount(t *testing.T) {
	s, d, m1, _ := openDiscQueueTestStore(t)
	now := time.Now()
	attA := Attachment{ID: "a_aaaaaaaa", Name: "a.png", Path: filepath.Join(AttachmentDir(d.LocalID), "a_aaaaaaaa", "a.png"), Size: 10}
	attB := Attachment{ID: "a_bbbbbbbb", Name: "b.png", Path: filepath.Join(AttachmentDir(d.LocalID), "a_bbbbbbbb", "b.png"), Size: 20}

	// 另存一条正式消息复用 attA，验证引用计数保护不会误返回 attA 删除
	if _, _, _, err := s.PostMessageMulti(PostInput{
		Discussion:  d.Key,
		Body:        "posted with A",
		Attachments: []Attachment{attA},
		At:          now,
	}); err != nil {
		t.Fatal(err)
	}

	q, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion:  d.Key,
		Target:      m1.ID,
		Body:        "",
		Attachments: []Attachment{attA, attB},
		At:          now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDiscQueuePaused(d.Key, true, DiscQueuePauseUserStop, ""); err != nil {
		t.Fatal(err)
	}

	// 单删 attB：保留整条（仍剩 attA），且返回 attB 供磁盘删除
	rm1, del1, err := s.RemoveDiscQueuedMessage(d.Key, q.ID, attB.ID)
	if err != nil {
		t.Fatalf("remove attB: %v", err)
	}
	if len(rm1.Attachments) != 1 || rm1.Attachments[0].ID != attA.ID {
		t.Fatalf("remaining attachments = %+v", rm1.Attachments)
	}
	if len(del1) != 1 || del1[0] != attB.ID {
		t.Fatalf("deleted attIDs = %v, want [%s]", del1, attB.ID)
	}

	// 再单删 attA：正文与附件全空 -> 自动删除整条且复位 queue_paused=0；但 attA 仍被正式消息引用 -> 不返回删除
	_, del2, err := s.RemoveDiscQueuedMessage(d.Key, q.ID, attA.ID)
	if err != nil {
		t.Fatalf("remove attA: %v", err)
	}
	if len(del2) != 0 {
		t.Fatalf("attA still referenced by disc_messages, must not be deleted: %v", del2)
	}
	rem, _ := s.ListQueuedDiscMessages(d.Key)
	if len(rem) != 0 {
		t.Fatalf("expected empty queue, got %+v", rem)
	}
	gotD, _ := s.Discussion(d.Key)
	if gotD.QueuePaused {
		t.Fatalf("queue_paused should reset to false when queue emptied")
	}
}

func TestDiscQueueAtomicPauseOnStopAndFrontOfQueuePromote(t *testing.T) {
	s, d, m1, _ := openDiscQueueTestStore(t)
	now := time.Now()

	// 先制造一条正在执行的轮次 + 一条排在后面的飞书 ExecQueued 轮次
	_, exec1, _, err := s.PostMessage(PostInput{Discussion: d.Key, Body: "running turn", Target: m1.ID, At: now})
	if err != nil {
		t.Fatal(err)
	}
	_, ok, err := s.ClaimExecution(ClaimInput{
		Exec:   exec1.ID,
		TaskID: "k_run1",
		Render: func(ContextSource) (string, []ContextEnd) { return "ctx", nil },
		At:     now.Add(time.Second),
	})
	if err != nil || !ok {
		t.Fatalf("ClaimExecution: ok=%v err=%v", ok, err)
	}
	if err := s.BindWorker(exec1.ID, Task{ID: "k_run1", Title: "r1", Spec: "s", WorkspaceID: "w_1", Worker: "t_1", Agent: "claude", Status: TaskRunning, DiscussionID: d.Key, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	_, larkExec, _, err := s.PostMessage(PostInput{
		Discussion: d.Key,
		ClientID:   "lark-ext-1",
		Body:       "lark msg",
		Target:     m1.ID,
		At:         now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 入队两条预发送草稿
	q1, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{Discussion: d.Key, Target: m1.ID, Body: "draft 1", At: now.Add(3 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	q2, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{Discussion: d.Key, Target: m1.ID, Body: "draft 2", At: now.Add(4 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}

	// 软停传 pauseLocalQueue=true：同一事务内结算轮次并置 queue_paused=1
	if _, ok, err := s.StopRunningExecutionKeepWorker("k_run1", exec1.ID, "stopped by user", true, now.Add(5*time.Second)); err != nil || !ok {
		t.Fatalf("StopRunningExecutionKeepWorker: ok=%v err=%v", ok, err)
	}
	gotD, _ := s.Discussion(d.Key)
	if !gotD.QueuePaused || gotD.QueuePauseReason != DiscQueuePauseUserStop {
		t.Fatalf("expected atomic queue pause user_stop, got paused=%v reason=%q", gotD.QueuePaused, gotD.QueuePauseReason)
	}

	// 调度器 RequireUnpaused=true 时必须拒绝提升
	if _, err := s.PromoteDiscQueuedMessage(PromoteDiscQueuedInput{
		Discussion:      d.Key,
		QueueID:         q1.ID,
		RequireUnpaused: true,
		At:              now.Add(6 * time.Second),
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when RequireUnpaused=true on paused queue, got %v", err)
	}

	// sendNow(q2) 使用 FrontOfQueue=true, RequireUnpaused=false：
	// 1. 保留 queue_paused=true（因 q1 仍在队列）
	// 2. QueueOrder 严格排在 larkExec 之前
	// 3. ClientID 带 "discq-" 前缀跳过合并与防抖
	res, err := s.PromoteDiscQueuedMessage(PromoteDiscQueuedInput{
		Discussion:      d.Key,
		QueueID:         q2.ID,
		FrontOfQueue:    true,
		RequireUnpaused: false,
		At:              now.Add(7 * time.Second),
	})
	if err != nil {
		t.Fatalf("PromoteDiscQueuedMessage(q2): %v", err)
	}
	if !res.QueuePaused || res.RemainingCount != 1 {
		t.Fatalf("sendNow with remaining item must keep paused=true, got paused=%v rem=%d", res.QueuePaused, res.RemainingCount)
	}
	if !IsUnmergeableClientID(res.Message.ClientID) {
		t.Fatalf("expected discq- unmergeable clientId, got %q", res.Message.ClientID)
	}
	mq, err := s.MemberQueue(m1.ID)
	if err != nil || len(mq) != 2 || mq[0].ID != res.Executions[0].ID || mq[1].ID != larkExec.ID {
		t.Fatalf("sendNow execution must sort ahead of larkExec: got %+v", mq)
	}

	// 再 sendNow(q1)：队列清空后自动复位 queue_paused=false
	res2, err := s.PromoteDiscQueuedMessage(PromoteDiscQueuedInput{
		Discussion:      d.Key,
		QueueID:         q1.ID,
		FrontOfQueue:    true,
		RequireUnpaused: false,
		At:              now.Add(8 * time.Second),
	})
	if err != nil {
		t.Fatalf("PromoteDiscQueuedMessage(q1): %v", err)
	}
	if res2.QueuePaused || res2.RemainingCount != 0 {
		t.Fatalf("emptying queue must clear queue_paused, got paused=%v rem=%d", res2.QueuePaused, res2.RemainingCount)
	}
	gotD, _ = s.Discussion(d.Key)
	if gotD.QueuePaused {
		t.Fatalf("discussion.queue_paused must be cleared after last item promoted")
	}
}

func TestDiscQueueLifecycleGuards(t *testing.T) {
	s, d, m1, m2 := openDiscQueueTestStore(t)
	now := time.Now()
	att1 := Attachment{ID: "a_11111111", Name: "1.txt", Path: filepath.Join(AttachmentDir(d.LocalID), "a_11111111", "1.txt"), Size: 5}
	att2 := Attachment{ID: "a_22222222", Name: "2.txt", Path: filepath.Join(AttachmentDir(d.LocalID), "a_22222222", "2.txt"), Size: 5}

	qM1, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{Discussion: d.Key, Target: m1.ID, Body: "for m1", Attachments: []Attachment{att1}, At: now})
	if err != nil {
		t.Fatal(err)
	}
	qM2, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{Discussion: d.Key, Target: m2.ID, Body: "for m2", Attachments: []Attachment{att2}, At: now.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDiscQueuePaused(d.Key, true, DiscQueuePauseUserStop, ""); err != nil {
		t.Fatal(err)
	}

	// 1. SetArchived（非强制）在仅有预发送队列项时返回 ErrBusyDiscuss
	if err := s.SetArchived(d.Key, true, now); !errors.Is(err, ErrBusyDiscuss) {
		t.Fatalf("SetArchived with queued draft = %v, want ErrBusyDiscuss", err)
	}
	// 2. RestartDiscussionSessions(force=false) 同样返回 ErrBusyDiscuss
	if _, _, _, _, err := s.RestartDiscussionSessions(d.Key, []string{m1.ID}, false, "restart", now); !errors.Is(err, ErrBusyDiscuss) {
		t.Fatalf("RestartDiscussionSessions(force=false) with queued draft = %v, want ErrBusyDiscuss", err)
	}

	// 3. DrainMemberForReset 仅清理目标成员 m1 的队列项，不误删 m2
	_, _, delM1, err := s.DrainMemberForReset(m1.ID, "reset", now)
	if err != nil {
		t.Fatalf("DrainMemberForReset(m1): %v", err)
	}
	if len(delM1) != 1 || delM1[0] != att1.ID {
		t.Fatalf("expected att1 returned for cleanup, got %v", delM1)
	}
	rem, _ := s.ListQueuedDiscMessages(d.Key)
	if len(rem) != 1 || rem[0].ID != qM2.ID {
		t.Fatalf("m2 draft should remain intact after m1 reset, got %+v", rem)
	}
	_ = qM1

	// 4. 非强制 RemoveMember 在成员仍有 queued 草稿时应返回 ErrBusyMember，强制移除才清理草稿并复位 queue_paused=0
	if _, err := s.RemoveMember(m2.ID, now); !errors.Is(err, ErrBusyMember) {
		t.Fatalf("non-force RemoveMember(m2) with queued draft: err=%v, want ErrBusyMember", err)
	}
	_, delM2, err := s.RemoveMemberWithCleanup(m2.ID, true, now)
	if err != nil {
		t.Fatalf("RemoveMemberWithCleanup(m2): %v", err)
	}
	if len(delM2) != 1 || delM2[0] != att2.ID {
		t.Fatalf("expected att2 returned for cleanup, got %v", delM2)
	}
	gotD, _ := s.Discussion(d.Key)
	if gotD.QueuePaused {
		t.Fatalf("queue_paused should reset when last member's draft removed")
	}

	// 5. 仅剩单活跃成员 m1 时，target='' 的条目在 ArchiveAndDrainDiscussion 强制归档时一并清理并返回待清附件
	att3 := Attachment{ID: "a_33333333", Name: "3.txt", Path: filepath.Join(AttachmentDir(d.LocalID), "a_33333333", "3.txt"), Size: 5}
	if _, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{Discussion: d.Key, Target: "", Body: "empty target draft", Attachments: []Attachment{att3}, At: now}); err != nil {
		t.Fatal(err)
	}
	_, _, delArch, err := s.ArchiveAndDrainDiscussion(d.Key, "force archive", now)
	if err != nil {
		t.Fatalf("ArchiveAndDrainDiscussion: %v", err)
	}
	if len(delArch) != 1 || delArch[0] != att3.ID {
		t.Fatalf("expected att3 returned on force archive, got %v", delArch)
	}
	remAfterArch, _ := s.ListQueuedDiscMessages(d.Key)
	if len(remAfterArch) != 0 {
		t.Fatalf("expected 0 queued drafts after force archive, got %+v", remAfterArch)
	}
}

func TestDiscQueueRecallLeaseAndPurge(t *testing.T) {
	s, d, m1, _ := openDiscQueueTestStore(t)
	now := time.Now()
	attKeep := Attachment{ID: "a_keep0001", Name: "k.png", Path: filepath.Join(AttachmentDir(d.LocalID), "a_keep0001", "k.png"), Size: 10}
	attDrop := Attachment{ID: "a_drop0002", Name: "d.png", Path: filepath.Join(AttachmentDir(d.LocalID), "a_drop0002", "d.png"), Size: 10}

	q, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion:  d.Key,
		Target:      m1.ID,
		Body:        "with two images",
		Attachments: []Attachment{attKeep, attDrop},
		At:          now,
	})
	if err != nil {
		t.Fatal(err)
	}
	recalled, err := s.RecallDiscQueuedMessage(d.Key, q.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	// 24h 内复用 attKeep
	gotAtts, err := s.LookupRecalledAttachments(d.Key, []RecalledAttachmentRef{{Token: recalled.RecalledToken, AttachmentID: attKeep.ID}}, now.Add(23*time.Hour))
	if err != nil || len(gotAtts) != 1 || gotAtts[0].ID != attKeep.ID {
		t.Fatalf("LookupRecalledAttachments within 24h = (%+v, %v)", gotAtts, err)
	}
	// 重新入队只带 attKeep
	if _, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion:  d.Key,
		Target:      m1.ID,
		Body:        "re-enqueued with keep only",
		Attachments: gotAtts,
		At:          now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// 超过 24h 后拒绝复用
	if _, err := s.LookupRecalledAttachments(d.Key, []RecalledAttachmentRef{{Token: recalled.RecalledToken, AttachmentID: attDrop.ID}}, now.Add(25*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after 24h TTL, got %v", err)
	}
	// 过期清理仅返回零引用的 attDrop，保留仍被引用的 attKeep
	cleanup, err := s.PurgeExpiredRecalledDiscMessages(now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if ids := cleanup[d.Key]; len(ids) != 1 || ids[0] != attDrop.ID {
		t.Fatalf("PurgeExpiredRecalledDiscMessages cleanup = %v, want [%s]", ids, attDrop.ID)
	}
}

func TestTasksByCoordinatorsAndOriginsRecent(t *testing.T) {
	s, d, m1, _ := openDiscQueueTestStore(t)
	now := time.Now()
	recentEnd := now.Add(-2 * time.Minute)
	oldEnd := now.Add(-15 * time.Minute)

	tasks := []struct {
		t      Task
		endAt  *time.Time
		origin bool
	}{
		{Task{ID: "k_run", Title: "running", Spec: "s", Coordinator: "t_root", WorkspaceID: "w_1", Worker: "t_w1", Agent: "claude", Status: TaskRunning, CreatedAt: now}, nil, true},
		{Task{ID: "k_done_rec", Title: "done recent", Spec: "s", Coordinator: "t_root", WorkspaceID: "w_1", Worker: "t_w2", Agent: "codex", Status: TaskDone, Summary: "ok", CreatedAt: now.Add(-3 * time.Minute)}, &recentEnd, true},
		{Task{ID: "k_done_old", Title: "done old", Spec: "s", Coordinator: "t_root", WorkspaceID: "w_1", Worker: "t_w3", Agent: "codex", Status: TaskDone, CreatedAt: now.Add(-20 * time.Minute)}, &oldEnd, true},
		{Task{ID: "k_lost", Title: "lost recent", Spec: "s", Coordinator: "t_root", WorkspaceID: "w_1", Worker: "t_w4", Agent: "codex", Status: TaskLost, CreatedAt: now.Add(-3 * time.Minute)}, &recentEnd, false},
	}
	for _, tc := range tasks {
		if err := s.AddTask(tc.t); err != nil {
			t.Fatal(err)
		}
		if tc.endAt != nil {
			if _, err := s.db.Exec(`UPDATE tasks SET status=?, ended_at=? WHERE id=?`, tc.t.Status, ms(*tc.endAt), tc.t.ID); err != nil {
				t.Fatal(err)
			}
		}
		if tc.origin {
			if err := s.SaveTaskOrigin(TaskOrigin{TaskID: tc.t.ID, DiscussionKey: d.Key, MemberID: m1.ID, CreatedAt: tc.t.CreatedAt}); err != nil {
				t.Fatal(err)
			}
		}
	}

	cutoff := now.Add(-10 * time.Minute)
	got, err := s.TasksByCoordinatorsRecentContext(context.Background(), []string{"t_root"}, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "k_done_rec" && got[1].ID != "k_done_rec" {
		t.Fatalf("expected 2 recent/running tasks (k_run + k_done_rec), got %+v", got)
	}
	origins, err := s.OriginTaskIDsForDiscussionRecentContext(context.Background(), d.Key, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if len(origins[m1.ID]) != 2 {
		t.Fatalf("expected 2 recent/running origin IDs for %s, got %+v", m1.ID, origins)
	}
}

func TestDiscQueuePromotingRecoveryPromotedIdempotencyAndSnapshot(t *testing.T) {
	s, d, m1, _ := openDiscQueueTestStore(t)
	now := time.Now()

	// 1. BeginPromote / AbortPromote / RecoverPromotingDiscQueuedMessages（P1-3）
	q1, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion: d.Key,
		ClientID:   "cid-promote-1",
		Target:     m1.ID,
		Body:       "promote me once",
		At:         now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginPromoteDiscQueuedMessage(d.Key, q1.ID); err != nil {
		t.Fatalf("BeginPromoteDiscQueuedMessage: %v", err)
	}
	// 处于 promoting 态时，重复 BeginPromote、Recall 与 Remove 均应返回 ErrConflict
	if _, err := s.BeginPromoteDiscQueuedMessage(d.Key, q1.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("second BeginPromote: err=%v, want ErrConflict", err)
	}
	if _, err := s.RecallDiscQueuedMessage(d.Key, q1.ID, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("Recall during promoting: err=%v, want ErrConflict", err)
	}
	if _, _, err := s.RemoveDiscQueuedMessage(d.Key, q1.ID, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("Remove during promoting: err=%v, want ErrConflict", err)
	}
	// 模拟崩溃重启自愈：promoting 恢复为 queued
	recovered, err := s.RecoverPromotingDiscQueuedMessages()
	if err != nil || recovered != 1 {
		t.Fatalf("RecoverPromotingDiscQueuedMessages = (%d, %v), want (1, nil)", recovered, err)
	}
	gotQ1, _ := s.DiscQueuedMessage(q1.ID)
	if gotQ1.State != DiscQueueStateQueued {
		t.Fatalf("expected recovered state=queued, got %s", gotQ1.State)
	}

	// 2. 再次预占并提升后保留 state='promoted' 墓碑保障 client_id 幂等（P1-2）
	if _, err := s.BeginPromoteDiscQueuedMessage(d.Key, q1.ID); err != nil {
		t.Fatal(err)
	}
	prom, err := s.PromoteDiscQueuedMessage(PromoteDiscQueuedInput{
		Discussion:    d.Key,
		QueueID:       q1.ID,
		FromPromoting: true,
		At:            now,
	})
	if err != nil || len(prom.Executions) != 1 {
		t.Fatalf("PromoteDiscQueuedMessage: (%+v, %v)", prom, err)
	}
	dupItem, dup, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion: d.Key,
		ClientID:   "cid-promote-1",
		Target:     m1.ID,
		Body:       "promote me once",
		At:         now.Add(time.Second),
	})
	if err != nil || !dup || dupItem.State != DiscQueueStatePromoted {
		t.Fatalf("expected promoted client_id idempotent hit, got item=%+v dup=%v err=%v", dupItem, dup, err)
	}
	// 24h 后 PurgeExpiredRecalledDiscMessages 回收 promoted 墓碑
	if _, err := s.PurgeExpiredRecalledDiscMessages(now.Add(DiscQueueRecallTTL + time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DiscQueuedMessage(q1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected expired promoted tombstone to be purged, got err=%v", err)
	}

	// 3. frontMemberQueueOrderTx 同时考量 held/blocked 并在触底 queue_order=1 时顺延（P1-4）
	if _, err := s.HoldExecution(prom.Executions[0].ID, "concurrent:other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE disc_executions SET queue_order=1 WHERE id=?`, prom.Executions[0].ID); err != nil {
		t.Fatal(err)
	}
	qFront, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion: d.Key,
		Target:     m1.ID,
		Body:       "front of held",
		At:         now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	frontRes, err := s.PromoteDiscQueuedMessage(PromoteDiscQueuedInput{
		Discussion:   d.Key,
		QueueID:      qFront.ID,
		FrontOfQueue: true,
		At:           now.Add(2 * time.Second),
	})
	if err != nil || len(frontRes.Executions) != 1 {
		t.Fatalf("Promote FrontOfQueue over held: (%+v, %v)", frontRes, err)
	}
	heldAfter, _ := s.Execution(prom.Executions[0].ID)
	if frontRes.Executions[0].QueueOrder != 1 || heldAfter.QueueOrder != 2 {
		t.Fatalf("expected front=1 and shifted held=2, got front=%d held=%d", frontRes.Executions[0].QueueOrder, heldAfter.QueueOrder)
	}

	// 4. DiscQueueSnapshot 在单只读快照事务中返回一致的队列与暂停状态（P2-5）
	if _, _, err := s.EnqueueDiscMessage(EnqueueDiscMessageInput{
		Discussion: d.Key,
		Target:     m1.ID,
		Body:       "snap item",
		At:         now.Add(3 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDiscQueuePaused(d.Key, true, DiscQueuePauseUserStop, ""); err != nil {
		t.Fatal(err)
	}
	drafts, paused, reason, pauseErr, err := s.DiscQueueSnapshot(context.Background(), d.Key)
	if err != nil || len(drafts) != 1 || !paused || reason != DiscQueuePauseUserStop || pauseErr != "" {
		t.Fatalf("DiscQueueSnapshot = (len=%d paused=%v reason=%q errText=%q err=%v)", len(drafts), paused, reason, pauseErr, err)
	}
}
